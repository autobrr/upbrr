// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { execFile, spawn, type ChildProcess } from "node:child_process";
import { access, mkdtemp, mkdir, readFile, rm, truncate, writeFile } from "node:fs/promises";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { expect, type Page } from "@playwright/test";
import type { ActiveInputSnapshot } from "../../src/api/generated/release-workflow";
import { waitForHTTP } from "./appReadiness";

const here = path.dirname(fileURLToPath(import.meta.url));
export const repoRoot = path.resolve(here, "../../..");
export const e2eBinary = path.join(
  repoRoot,
  "dist",
  process.platform === "win32" ? "upbrr-e2e.exe" : "upbrr-e2e",
);

/** Shared semantic fixture used to compare CLI, embedded WebUI, and HTTP-only behavior. */
export const releaseWorkflowParityFixture = {
  trackerID: "BTN",
  releaseDisplayName: "E2E.Movie.2026.1080p.WEB-DL",
  expectedTrackerUploads: 1,
  expectedClientSearchesForPreparation: 1,
  expectedClientSearchesForReviewedUpload: 3,
} as const;

const png1x1 = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAAD0lEQVR4nAACAP3/Av8DAAEFAQJnLD7dAAAAAElFTkSuQmCC",
  "base64",
);

const e2eTorrentFixture =
  "d8:announce13:http://e2e.ee4:infod6:lengthi0e4:name8:test.txt12:piece lengthi16384e6:pieces0:ee";
const startAppBindAttempts = 5;

type FakeCounters = {
  trackerUploads: number;
  imageUploads: number;
  clientSearches: number;
  clientInjections: number;
};

type FakeServer = {
  url: string;
  counters: FakeCounters;
  trackerUploadBodies: Buffer[];
  /** Holds one synthetic backend stage; release may return an HTTP failure. */
  holdWorkflowStage: (stage: string) => {
    entered: Promise<void>;
    release: (status?: number) => void;
  };
  workflowStageVisits: string[];
  delayTrackerUploads: (delayMs: number) => void;
  delayClientInjections: (delayMs: number) => void;
  close: () => Promise<void>;
};

export type E2EWorkspace = {
  root: string;
  configPath: string;
  dbPath: string;
  authCounterPath: string;
  sourcePath: string;
  screenshotPath: string;
  fake: FakeServer;
  env: NodeJS.ProcessEnv;
  /** Current embedded server URL after startApp succeeds. */
  appURL?: string;
  cleanup: () => Promise<void>;
};

export type AppServer = {
  url: string;
  output: () => string;
  stop: () => Promise<void>;
  /** Kills the child without graceful shutdown to exercise restart recovery. */
  crash: () => Promise<void>;
};

type StartAppOptions = {
  /** External base path passed to `upbrr serve --base-url`; empty or "/" uses root mode. */
  baseURL?: string;
  /** Set false when restarting the same persisted workflow database. */
  seed?: boolean;
  /** Use the isolated account created by the harness instead of the dev auth bypass. */
  devNoAuth?: boolean;
  /** Allows crash-recovery scenarios to wait for live production leases to expire. */
  startupTimeoutMs?: number;
};

type E2EWorkspaceOptions = {
  screenshotCount?: number;
  useLargestPlaylist?: boolean;
  preparedMediaInfo?: boolean;
  /** Provides a small valid PCM source and exposes authoritative audio-track facts. */
  audioAnalysis?: boolean;
  hdrAnalysis?: boolean | "decoded" | "metadata_audio";
  /** Overrides the synthetic audio duration; long fixtures are written sparsely. */
  audioAnalysisDurationSeconds?: number;
  /** Selects the fake metadata and source-name shape; defaults to a movie. */
  mediaKind?: "movie" | "tv";
};

/** Creates an isolated E2E workspace with temp config, selected media fixture, and fake services. */
export async function createE2EWorkspace(options: E2EWorkspaceOptions = {}): Promise<E2EWorkspace> {
  const root = await mkdtemp(path.join(tmpdir(), "upbrr-e2e-"));
  const mediaDir = path.join(root, "media");
  await mkdir(mediaDir, { recursive: true });
  const mediaKind = options.mediaKind ?? "movie";
  const sourceName =
    mediaKind === "tv"
      ? "E2E.Show.2026.S01E01.1080p.WEB-DL.DD5.1.H264-UPBRR.mkv"
      : "E2E.Movie.2026.1080p.WEB-DL.DD5.1.H264-UPBRR.mkv";
  const sourcePath = path.join(mediaDir, sourceName);
  const screenshotPath = path.join(mediaDir, "shot-01.png");
  const mediaInfoPath = path.join(mediaDir, "MEDIAINFO.txt");
  const dbPath = path.join(root, "upbrr-e2e.db");
  const authCounterPath = path.join(root, "auth-counters.json");
  const configPath = path.join(root, "config.yaml");
  if (options.hdrAnalysis) {
    const fixture = path.join(
      repoRoot,
      "internal/services/hdranalysis/testdata",
      options.hdrAnalysis === "decoded" || options.hdrAnalysis === "metadata_audio"
        ? "decoded-pq-cuts-25.mkv"
        : "reordered-hybrid.mkv",
    );
    if (options.hdrAnalysis === "decoded" || options.hdrAnalysis === "metadata_audio") {
      await new Promise<void>((resolve, reject) => {
        execFile(
          "ffmpeg",
          [
            "-hide_banner",
            "-nostdin",
            "-loglevel",
            "error",
            "-i",
            fixture,
            "-f",
            "lavfi",
            "-i",
            "sine=frequency=1000:sample_rate=48000:duration=4.8",
            "-map",
            "0:v:0",
            "-map",
            "1:a:0",
            "-c:v",
            "copy",
            "-c:a",
            "pcm_s16le",
            // Both inputs are finite; -shortest can truncate reordered video packets.
            sourcePath,
          ],
          (error) => (error ? reject(error) : resolve()),
        );
      });
    } else {
      await writeFile(sourcePath, await readFile(fixture));
    }
  } else if (options.audioAnalysis) {
    await writeStereoPCMFixture(sourcePath, options.audioAnalysisDurationSeconds ?? 2, 48_000);
  } else {
    await writeFile(sourcePath, "e2e media fixture\n");
  }
  await writeFile(screenshotPath, png1x1);
  if (options.preparedMediaInfo) {
    await writeFile(mediaInfoPath, "General\nUnique ID : e2e-unique-id\nVideo\nFormat : AVC\n");
  }
  // Preflight reads a fresh banned-group cache before refreshing from AITHER.
  const bannedGroupCache = path.join(root, "cache", "banned");
  await mkdir(bannedGroupCache, { recursive: true });
  await writeFile(
    path.join(bannedGroupCache, "AITHER_banned_groups.json"),
    JSON.stringify({ banned_groups: "" }),
    { mode: 0o600 },
  );
  const fake = await startFakeServer();
  await writeFile(
    configPath,
    buildConfig(dbPath, options.screenshotCount, options.useLargestPlaylist),
  );
  const env = {
    ...process.env,
    UPBRR_E2E_FAKE_SERVICES: "1",
    UPBRR_E2E_TRACKER_URL: fake.url,
    UPBRR_E2E_IMAGE_URL: fake.url,
    UPBRR_E2E_CLIENT_URL: fake.url,
    UPBRR_E2E_SCREENSHOT_PATH: screenshotPath,
    UPBRR_E2E_MEDIAINFO_PATH: options.preparedMediaInfo ? mediaInfoPath : "",
    UPBRR_E2E_AUTH_COUNTER_PATH: authCounterPath,
    UPBRR_E2E_MEDIA_KIND: mediaKind,
    UPBRR_E2E_AUDIO_ANALYSIS: options.audioAnalysis ? "1" : "",
    UPBRR_E2E_HDR_ANALYSIS:
      options.hdrAnalysis === "decoded" || options.hdrAnalysis === "metadata_audio"
        ? "decoded"
        : options.hdrAnalysis
          ? "1"
          : "",
  };
  return {
    root,
    configPath,
    dbPath,
    authCounterPath,
    sourcePath,
    screenshotPath,
    fake,
    env,
    cleanup: async () => {
      await fake.close();
      await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 });
    },
  };
}

async function writeStereoPCMFixture(
  outputPath: string,
  durationSeconds: number,
  sampleRate: number,
): Promise<void> {
  if (!Number.isInteger(durationSeconds) || durationSeconds <= 0) {
    throw new Error("audio analysis fixture duration must be a positive whole number");
  }
  const dataSize = stereoPCMDataSize(durationSeconds, sampleRate);
  if (durationSeconds > 10) {
    await writeFile(outputPath, stereoPCMHeader(dataSize, sampleRate));
    await truncate(outputPath, 44 + dataSize);
    return;
  }
  await writeFile(outputPath, stereoPCMFixture(durationSeconds, sampleRate));
}

function stereoPCMDataSize(durationSeconds: number, sampleRate: number): number {
  return durationSeconds * sampleRate * 2 * 2;
}

function stereoPCMHeader(dataSize: number, sampleRate: number): Buffer {
  const channels = 2;
  const bytesPerSample = 2;
  const header = Buffer.alloc(44);

  header.write("RIFF", 0, "ascii");
  header.writeUInt32LE(36 + dataSize, 4);
  header.write("WAVE", 8, "ascii");
  header.write("fmt ", 12, "ascii");
  header.writeUInt32LE(16, 16);
  header.writeUInt16LE(1, 20);
  header.writeUInt16LE(channels, 22);
  header.writeUInt32LE(sampleRate, 24);
  header.writeUInt32LE(sampleRate * channels * bytesPerSample, 28);
  header.writeUInt16LE(channels * bytesPerSample, 32);
  header.writeUInt16LE(bytesPerSample * 8, 34);
  header.write("data", 36, "ascii");
  header.writeUInt32LE(dataSize, 40);
  return header;
}

function stereoPCMFixture(durationSeconds: number, sampleRate: number): Buffer {
  const channels = 2;
  const bytesPerSample = 2;
  const frameCount = durationSeconds * sampleRate;
  const dataSize = stereoPCMDataSize(durationSeconds, sampleRate);
  const fixture = Buffer.alloc(44 + dataSize);
  stereoPCMHeader(dataSize, sampleRate).copy(fixture);

  for (let frame = 0; frame < frameCount; frame += 1) {
    const offset = 44 + frame * channels * bytesPerSample;
    fixture.writeInt16LE(
      Math.round(Math.sin((2 * Math.PI * 375 * frame) / sampleRate) * 16_000),
      offset,
    );
    fixture.writeInt16LE(
      Math.round(Math.sin((2 * Math.PI * 750 * frame) / sampleRate) * 8_000),
      offset + bytesPerSample,
    );
  }
  return fixture;
}

/** Adds a second normal-file source for active-input switching scenarios. */
export async function createAlternateSourceFixture(workspace: E2EWorkspace): Promise<string> {
  const sourcePath = path.join(
    workspace.root,
    "media",
    "E2E.Alternate.2026.1080p.WEB-DL.DD5.1.H264-GRP.mkv",
  );
  await writeFile(sourcePath, "alternate e2e media fixture\n");
  return sourcePath;
}

export type E2EAuthCounters = Readonly<{
  capabilityCalls: number;
  validationCalls: number;
  loginAttempts: number;
  validations: Readonly<Record<string, number>>;
}>;

/** Reads deterministic in-process auth fake counters without tracker network I/O. */
export async function readE2EAuthCounters(workspace: E2EWorkspace): Promise<E2EAuthCounters> {
  try {
    return JSON.parse(await readFile(workspace.authCounterPath, "utf8")) as E2EAuthCounters;
  } catch {
    return {
      capabilityCalls: 0,
      validationCalls: 0,
      loginAttempts: 0,
      validations: {},
    };
  }
}

/** Adds a minimal parseable BDMV source without invoking any external disc tool. */
export async function createBluraySourceFixture(workspace: E2EWorkspace): Promise<string> {
  const discRoot = path.join(workspace.root, "media", "Example Disc");
  await writeBlurayDisc(discRoot, "single");
  return discRoot;
}

/** Adds two BDMV roots with the same playlist basename under one collection. */
export async function createMultiBluraySourceFixture(workspace: E2EWorkspace): Promise<string> {
  const collectionRoot = path.join(workspace.root, "media", "Example BDMV Collection");
  for (const discName of ["Disc 1", "Disc 2"]) {
    await writeBlurayDisc(path.join(collectionRoot, discName), discName);
  }
  return collectionRoot;
}

async function writeBlurayDisc(discRoot: string, contentLabel: string): Promise<void> {
  const bdmvRoot = path.join(discRoot, "BDMV");
  const playlistDir = path.join(bdmvRoot, "PLAYLIST");
  const streamDir = path.join(bdmvRoot, "STREAM");
  await mkdir(playlistDir, { recursive: true });
  await mkdir(streamDir, { recursive: true });

  const playlist = Buffer.alloc(64);
  playlist.write("MPLS", 0, "ascii");
  playlist.write("0200", 4, "ascii");
  playlist.writeUInt32BE(32, 8);
  playlist.writeUInt32BE(64, 12);
  playlist.writeUInt32BE(0, 16);
  playlist.writeUInt32BE(30, 32);
  playlist.writeUInt16BE(1, 38);
  playlist.writeUInt16BE(0, 40);
  playlist.writeUInt16BE(20, 42);
  playlist.write("00001", 44, "ascii");
  playlist.write("M2TS", 49, "ascii");
  playlist.writeUInt32BE(0, 56);
  playlist.writeUInt32BE(45_000 * 120, 60);
  await writeFile(path.join(playlistDir, "00001.mpls"), playlist);
  await writeFile(path.join(streamDir, "00001.m2ts"), `synthetic Blu-ray stream ${contentLabel}\n`);
}

/** Adds a minimal DVD folder layout without invoking external disc tooling. */
export async function createDVDSourceFixture(workspace: E2EWorkspace): Promise<string> {
  const discRoot = path.join(workspace.root, "media", "Example DVD");
  await writeDVDDisc(discRoot, "single");
  return discRoot;
}

/** Adds two VIDEO_TS roots under one collection. */
export async function createMultiDVDSourceFixture(workspace: E2EWorkspace): Promise<string> {
  const collectionRoot = path.join(workspace.root, "media", "Example DVD Collection");
  for (const discName of ["Disc 1", "Disc 2"]) {
    await writeDVDDisc(path.join(collectionRoot, discName), discName);
  }
  return collectionRoot;
}

async function writeDVDDisc(discRoot: string, contentLabel: string): Promise<void> {
  const videoRoot = path.join(discRoot, "VIDEO_TS");
  await mkdir(videoRoot, { recursive: true });
  await writeFile(
    path.join(videoRoot, "VIDEO_TS.IFO"),
    `synthetic DVD control data ${contentLabel}\n`,
  );
  await writeFile(
    path.join(videoRoot, "VTS_01_1.VOB"),
    `synthetic DVD video data ${contentLabel}\n`,
  );
}

/**
 * Starts the embedded web server for a workspace and waits for auth status at
 * the configured base path before returning its browser URL. Startup retries
 * address-in-use failures because the reserved port is released before the
 * child process can bind it.
 */
export async function startApp(
  workspace: E2EWorkspace,
  options: StartAppOptions = {},
): Promise<AppServer> {
  if (options.seed !== false) await seedConfigDatabase(workspace);
  for (let attempt = 1; attempt <= startAppBindAttempts; attempt++) {
    try {
      return await startAppOnce(workspace, options);
    } catch (error) {
      if (attempt === startAppBindAttempts || !isAddressInUseStartupError(error)) {
        throw error;
      }
    }
  }
  throw new Error("server did not start");
}

async function startAppOnce(
  workspace: E2EWorkspace,
  options: StartAppOptions = {},
): Promise<AppServer> {
  const port = await reserveLoopbackPort();
  const origin = `http://127.0.0.1:${port}`;
  const basePath = normalizeBasePath(options.baseURL);
  const args = [
    "serve",
    "--config",
    workspace.configPath,
    "--host",
    "127.0.0.1",
    "--port",
    String(port),
  ];
  if (options.devNoAuth !== false) args.push("--dev-no-auth");
  if (basePath) {
    args.push("--base-url", basePath);
  }
  const child = spawn(e2eBinary, args, {
    cwd: repoRoot,
    // Authenticated tests must not launch the OS browser and steal desktop focus.
    env: { ...workspace.env, UPBRR_WEB_OPEN_BROWSER: "false" },
    stdio: ["ignore", "pipe", "pipe"],
    windowsHide: true,
  });
  const output: string[] = [];
  const streams: string[][] = [[], []];
  [child.stdout, child.stderr].forEach((stream, index) => {
    stream?.on("data", (chunk) => {
      const text = String(chunk);
      output.push(text);
      streams[index].push(text);
    });
  });
  try {
    await waitForHTTP(
      `${origin}${basePath}/api/auth/status`,
      child,
      output,
      streams,
      options.startupTimeoutMs,
    );
  } catch (error) {
    await stopProcess(child);
    throw error;
  }
  workspace.appURL = `${origin}${basePath ? `${basePath}/` : "/"}`;
  return {
    url: workspace.appURL,
    output: () => output.join(""),
    stop: async () => {
      await stopProcess(child);
    },
    crash: async () => {
      await crashProcess(child);
    },
  };
}

function isAddressInUseStartupError(error: unknown): boolean {
  if (!(error instanceof Error)) {
    return false;
  }
  return /address already in use|only one usage of each socket address|EADDRINUSE/i.test(
    error.message,
  );
}

function normalizeBasePath(value: string | undefined): string {
  const trimmed = value?.trim() ?? "";
  if (!trimmed || trimmed === "/") {
    return "";
  }
  const prefixed = trimmed.startsWith("/") ? trimmed : `/${trimmed}`;
  return prefixed.endsWith("/") ? prefixed.slice(0, -1) : prefixed;
}

async function seedConfigDatabase(workspace: E2EWorkspace) {
  const result = await runProcess(
    e2eBinary,
    ["--config", workspace.configPath, "--cleanup"],
    workspace.env,
  );
  if (result.code !== 0) {
    throw new Error(`failed to seed e2e config DB:\n${result.output}`);
  }
  await ensureE2EWebAuth(workspace);
}

async function ensureE2EWebAuth(workspace: E2EWorkspace) {
  try {
    await access(path.join(workspace.root, "web-auth.json"));
    return;
  } catch {
    // Create isolated synthetic browser auth material used by persistent API keys.
  }
  const result = await runProcess(
    e2eBinary,
    ["--create-auth", "--config", workspace.configPath],
    workspace.env,
    "e2e-user\nsynthetic-e2e-password\nsynthetic-e2e-password\n",
  );
  if (result.code !== 0) {
    throw new Error(`failed to create e2e web auth:\n${result.output}`);
  }
}

/** Generates one persistent API token through the authenticated app endpoint. */
export async function createE2EAPIToken(
  workspace: E2EWorkspace,
  owner = "e2e-client",
): Promise<string> {
  if (!workspace.appURL) {
    throw new Error("e2e app must be running before API credential creation");
  }
  const authResponse = await fetch(new URL("api/auth/status", workspace.appURL));
  if (!authResponse.ok) {
    throw new Error(`failed to load e2e auth status: HTTP ${authResponse.status}`);
  }
  const auth = (await authResponse.json()) as { csrfToken?: string };
  if (!auth.csrfToken) {
    throw new Error("e2e auth status did not return a CSRF token");
  }
  const response = await fetch(new URL("api/app/CreateAPIToken", workspace.appURL), {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-Csrf-Token": auth.csrfToken,
      Origin: new URL(workspace.appURL).origin,
    },
    body: JSON.stringify({
      name: `E2E ${owner}`,
      ownerId: owner,
      scopes: ["workflow:read", "workflow:write", "workflow:execute"],
    }),
  });
  if (!response.ok) {
    throw new Error(`failed to generate e2e API credential: HTTP ${response.status}`);
  }
  const created = (await response.json()) as { token?: string };
  if (!created.token) {
    throw new Error("API credential endpoint did not return a one-time value");
  }
  return created.token;
}

// The workspace defaults button has the same visible name as the release step.
export function releaseDescriptionsButton(page: Page) {
  return page
    .getByRole("navigation", { name: "Release workflow" })
    .getByRole("button", { name: "Descriptions", exact: true });
}

export async function fetchMetadata(
  page: Page,
  appUrl: string,
  sourcePath: string,
  releaseDisplayName: string = releaseWorkflowParityFixture.releaseDisplayName,
): Promise<ActiveInputSnapshot> {
  await page.goto(appUrl);
  await expect(page.getByRole("heading", { name: "Build Release Name" })).toBeVisible();
  await page.getByLabel("Source path", { exact: true }).fill(sourcePath);
  // Source history can cover the fetch button at narrow viewport widths.
  await page.getByLabel("Source path", { exact: true }).press("Escape");
  await expect(page.getByRole("listbox", { name: "Source path history" })).toBeHidden();
  const opened = page.waitForResponse((response) =>
    response.url().endsWith("/api/app/OpenActiveInput"),
  );
  await page.getByRole("button", { name: "Fetch metadata" }).click();
  const response = await opened;
  expect(response.ok()).toBe(true);
  const snapshot = (await response.json()) as ActiveInputSnapshot;
  expect(snapshot.current?.workflow.id).toBeTruthy();
  await expect(page.getByText(releaseDisplayName)).toBeVisible();
  const authoritative = await waitForMetadataReady(page, appUrl);
  await page.getByText("Select Trackers").click();
  await expect(page.getByText("BTN").first()).toBeVisible();
  await page.keyboard.press("Escape");
  return authoritative;
}

/** Waits for both backend input readiness and the frontend command loop to settle. */
export async function waitForMetadataReady(
  page: Page,
  appUrl: string,
): Promise<ActiveInputSnapshot> {
  let authoritative: ActiveInputSnapshot | undefined;
  await expect
    .poll(
      async () => {
        const current = await page
          .context()
          .request.get(new URL("api/app/GetActiveInput", appUrl).toString());
        if (!current.ok()) return { httpStatus: current.status() };
        authoritative = (await current.json()) as ActiveInputSnapshot;
        const workflow = authoritative.current;
        return {
          readiness: workflow?.inputReadiness?.status,
          operation: workflow?.operation?.status,
          phase: workflow?.operation?.phase,
        };
      },
      { timeout: 10_000 },
    )
    .toMatchObject({ readiness: "completed", operation: "completed" });
  await expect(page.getByRole("button", { name: "Fetch metadata", exact: true })).toBeEnabled();
  await expect(page.getByRole("button", { name: "Dupe Check", exact: true })).toBeEnabled();
  if (!authoritative) throw new Error("active input did not become ready");
  return authoritative;
}

/** Verifies one uploaded torrent names the collection and includes every expected path segment. */
export function expectSingleCollectionTorrentUpload(
  workspace: E2EWorkspace,
  collectionName: string,
  expectedPathSegments: readonly string[],
) {
  expect(workspace.fake.trackerUploadBodies).toHaveLength(1);
  const body = workspace.fake.trackerUploadBodies[0];
  expect(body.includes(Buffer.from(`${Buffer.byteLength(collectionName)}:${collectionName}`))).toBe(
    true,
  );
  for (const segment of expectedPathSegments) {
    expect(body.includes(Buffer.from(`${Buffer.byteLength(segment)}:${segment}`))).toBe(true);
  }
}

function buildConfig(dbPath: string, screenshotCount = 1, useLargestPlaylist = false): string {
  const yamlPath = dbPath.replaceAll("\\", "\\\\");
  return `main_settings:
  tmdb_api: "e2e"
  tracker_pass_checks: 1
  input_history_limit: 20
  db_path: "${yamlPath}"
image_hosting:
  img_host_1: "imgbb"
  imgbb_api: "e2e"
metadata:
  skip_auto_torrent: false
  keep_images: true
  use_largest_playlist: ${useLargestPlaylist}
screenshot_handling:
  screens: ${Math.max(1, Math.trunc(screenshotCount))}
  min_successful_image_uploads: 1
  cutoff_screens: 1
post_upload:
  max_concurrent_tracker_uploads: 1
logging:
  level: "debug"
  file_enabled: false
trackers:
  default_trackers: ["${releaseWorkflowParityFixture.trackerID}"]
  AITHER:
    api_key: "e2e"
    image_host: "imgbb"
  ANT:
    api_key: "e2e"
    image_host: "imgbb"
  FF:
    username: "e2e"
    password: "e2e"
  HDS:
    announce_url: "http://tracker.invalid/announce"
    image_host: "imgbb"
  PTP:
    username: "e2e"
    password: "e2e"
    image_host: "imgbb"
  BTN:
    api_key: "e2e"
    username: "e2e"
    password: "e2e"
    url: "http://127.0.0.1"
    image_host: "imgbb"
  OLD:
    api_key: "preserved"
    url: "http://retired.invalid"
torrent_clients: {}
`;
}

async function startFakeServer(): Promise<FakeServer> {
  const counters: FakeCounters = {
    trackerUploads: 0,
    imageUploads: 0,
    clientSearches: 0,
    clientInjections: 0,
  };
  const trackerUploadBodies: Buffer[] = [];
  const workflowStageVisits: string[] = [];
  const gates = new Map<
    string,
    { entered: () => void; waiting: Promise<void>; release: () => void; status: number }
  >();
  let trackerUploadDelayMs = 0;
  let clientInjectionDelayMs = 0;
  const server = createServer(async (req, res) => {
    if (req.method === "POST" && req.url?.startsWith("/workflow-stage/")) {
      const stage = req.url.slice("/workflow-stage/".length);
      workflowStageVisits.push(stage);
      const gate = gates.get(stage);
      gate?.entered();
      await gate?.waiting;
      writeJSON(res, gate?.status ?? 200, { ok: true });
      return;
    }
    if (req.method === "POST" && req.url === "/client-search") {
      counters.clientSearches++;
      writeJSON(res, 200, { ok: true });
      return;
    }
    if (req.method === "POST" && req.url === "/client-inject") {
      counters.clientInjections++;
      await delay(clientInjectionDelayMs);
      writeJSON(res, 200, { ok: true });
      return;
    }
    if (req.method === "POST" && req.url === "/upload") {
      const body = await readBody(req);
      if (body.includes(Buffer.from('name="tracker"'))) {
        counters.trackerUploads++;
        trackerUploadBodies.push(body);
        await delay(trackerUploadDelayMs);
      } else {
        counters.imageUploads++;
      }
      writeJSON(res, 200, { ok: true });
      return;
    }
    if (req.method === "GET" && req.url?.startsWith("/download/")) {
      res.writeHead(200, { "Content-Type": "application/x-bittorrent" });
      res.end(e2eTorrentFixture);
      return;
    }
    writeJSON(res, 404, { error: "not found" });
  });
  await listen(server);
  const address = server.address();
  if (!address || typeof address === "string") {
    throw new Error("fake server did not bind to a TCP port");
  }
  return {
    url: `http://127.0.0.1:${address.port}`,
    counters,
    trackerUploadBodies,
    workflowStageVisits,
    holdWorkflowStage: (stage) => {
      let entered!: () => void;
      let release!: () => void;
      const started = new Promise<void>((resolve) => {
        entered = resolve;
      });
      const waiting = new Promise<void>((resolve) => {
        release = resolve;
      });
      const gate = { entered, waiting, release, status: 200 };
      gates.set(stage, gate);
      return {
        entered: started,
        release: (status = 200) => {
          gate.status = status;
          release();
        },
      };
    },
    delayTrackerUploads: (delayMs) => {
      trackerUploadDelayMs = Math.max(0, delayMs);
    },
    delayClientInjections: (delayMs) => {
      clientInjectionDelayMs = Math.max(0, delayMs);
    },
    close: () => {
      gates.forEach((gate) => gate.release());
      return closeServer(server);
    },
  };
}

function delay(delayMs: number): Promise<void> {
  return delayMs > 0 ? new Promise((resolve) => setTimeout(resolve, delayMs)) : Promise.resolve();
}

async function reserveLoopbackPort(): Promise<number> {
  const server = createServer();
  await listen(server);
  const address = server.address();
  await closeServer(server);
  if (!address || typeof address === "string") {
    throw new Error("failed to reserve a TCP port");
  }
  return address.port;
}

function listen(server: Server): Promise<void> {
  return new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", () => {
      server.off("error", reject);
      resolve();
    });
  });
}

function closeServer(server: Server): Promise<void> {
  return new Promise((resolve, reject) => {
    server.close((error) => (error ? reject(error) : resolve()));
    server.closeAllConnections();
  });
}

function readBody(req: IncomingMessage): Promise<Buffer> {
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    req.on("data", (chunk) => chunks.push(Buffer.from(chunk)));
    req.on("end", () => resolve(Buffer.concat(chunks)));
    req.on("error", reject);
  });
}

function writeJSON(res: ServerResponse, status: number, payload: unknown) {
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(payload));
}

function stopProcess(child: ChildProcess): Promise<void> {
  if (child.exitCode !== null) {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      resolve();
    }, 5_000);
    child.once("exit", () => {
      clearTimeout(timer);
      resolve();
    });
    child.kill("SIGTERM");
  });
}

function crashProcess(child: ChildProcess): Promise<void> {
  if (child.exitCode !== null) {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    child.once("exit", () => resolve());
    child.kill("SIGKILL");
  });
}

function runProcess(
  command: string,
  args: string[],
  env: NodeJS.ProcessEnv,
  input?: string,
): Promise<{ code: number | null; output: string }> {
  return new Promise((resolve) => {
    const child = spawn(command, args, {
      cwd: repoRoot,
      env,
      stdio: [input === undefined ? "ignore" : "pipe", "pipe", "pipe"],
      windowsHide: true,
    });
    const output: string[] = [];
    child.stdout?.on("data", (chunk) => output.push(String(chunk)));
    child.stderr?.on("data", (chunk) => output.push(String(chunk)));
    child.on("close", (code) => resolve({ code, output: output.join("") }));
    if (input !== undefined) child.stdin?.end(input);
  });
}
