// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { randomUUID } from "node:crypto";
import type {
  ActiveInputSnapshot,
  ReleaseWorkflowCurrent,
  WorkflowGoal,
} from "../src/api/generated/release-workflow";
import { readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { crc32 } from "node:zlib";
import { expect, test, vi } from "vitest";
import {
  createE2EAPIToken,
  createE2EWorkspace,
  repoRoot,
  startApp,
  type AppServer,
} from "./helpers/e2eHarness";
import type { HistoryOverview } from "../src/types";
import { ReleaseWorkflowV1Client } from "./helpers/releaseWorkflowV1Client";

test.each(["/", "/upbrr/"])("serves the embedded shell and resources at %s", async (baseURL) => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { baseURL });
    const url = app.url;
    const routes = JSON.parse(
      await readFile(
        path.join(repoRoot, "internal/webserver/testdata/ui-route-paths.json"),
        "utf8",
      ),
    ) as string[];
    const root = await fetch(url);
    expect(root.status).toBe(200);
    const shell = await root.text();
    expect(shell).toContain('id="root"');

    const assets = [...shell.matchAll(/(?:src|href)="([^"]+\.(?:css|js|webmanifest))"/g)].map(
      ([, asset]) => asset,
    );
    expect(assets).toEqual(
      expect.arrayContaining([
        baseURL + "appearance-bootstrap.js",
        baseURL + "site.webmanifest",
        expect.stringMatching(new RegExp(`^${baseURL}assets/.+\\.js$`)),
        expect.stringMatching(new RegExp(`^${baseURL}assets/.+\\.css$`)),
      ]),
    );
    for (const asset of assets) {
      expect(asset.startsWith(baseURL)).toBe(true);
      const response = await fetch(new URL(asset, url));
      expect(response.status, asset).toBe(200);
      const contents = await response.text();
      expect(contents.length, asset).toBeGreaterThan(0);
      if (asset.endsWith(".webmanifest")) {
        expect(JSON.parse(contents)).toMatchObject({ start_url: baseURL, scope: baseURL });
      }
    }
    for (const route of routes) {
      const response = await fetch(new URL(route.slice(1), url), { redirect: "error" });
      expect(response.status, route).toBe(200);
      expect(await response.text()).toBe(shell);
    }
    for (const missing of ["assets/missing.js", "assets/missing.css", "unknown"]) {
      expect((await fetch(new URL(missing, url))).status).toBe(404);
    }
    if (baseURL !== "/") {
      expect((await fetch(new URL("/api/auth/status", url))).status).toBe(404);
    }

    const status = await fetch(new URL("api/auth/status", url));
    expect(status.status).toBe(200);
    const { csrfToken } = await status.json();
    const options = {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Origin: new URL(url).origin,
        "X-CSRF-Token": csrfToken,
      },
      body: JSON.stringify({ Domain: "AITHER" }),
    };
    const iconFile = await fetch(new URL("api/app/TrackerIcon", url), options);
    expect(iconFile.status).toBe(200);
    expect(iconFile.headers.get("content-type")).toBe("image/png");
    const bytes = Buffer.from(await iconFile.arrayBuffer());
    expect(bytes.readUInt32BE(16)).toBe(1);
    expect(bytes.readUInt32BE(20)).toBe(1);
    for (let offset = 8; offset < bytes.length; ) {
      const checksumOffset = offset + 8 + bytes.readUInt32BE(offset);
      expect(crc32(bytes.subarray(offset + 4, checksumOffset))).toBe(
        bytes.readUInt32BE(checksumOffset),
      );
      offset = checksumOffset + 4;
    }

    const iconData = await fetch(new URL("api/app/GetTrackerIcon", url), options);
    expect(iconData.status).toBe(200);
    expect(await iconData.json()).toBe("data:image/png;base64," + bytes.toString("base64"));

    if (baseURL === "/") return;
    // An idle stream sends a heartbeat before flushing headers.
    const events = await fetch(new URL("api/events", url), {
      headers: { "X-CSRF-Token": csrfToken },
      signal: AbortSignal.timeout(25_000),
    });
    expect(events.status).toBe(200);
    expect(events.headers.get("content-type")).toBe("text/event-stream");
    await events.body?.cancel();
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("scopes session cookies and protected calls under the configured base path", async () => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { baseURL: "/upbrr/", devNoAuth: false });
    const url = app.url;
    const origin = new URL(url).origin;
    const login = await fetch(new URL("api/auth/login", url), {
      method: "POST",
      headers: { "Content-Type": "application/json", Origin: origin },
      body: JSON.stringify({ username: "e2e-user", password: "synthetic-e2e-password" }),
    });
    expect(login.status).toBe(200);
    const session = login.headers.getSetCookie().find((value) => /; HttpOnly/i.test(value));
    expect(session?.includes("; Path=/upbrr")).toBe(true);
    const { csrfToken } = await login.json();
    expect(Boolean(csrfToken)).toBe(true);
    const cookie = session!.split(";")[0];
    const headers = {
      "Content-Type": "application/json",
      Origin: origin,
      Cookie: cookie,
      "X-CSRF-Token": csrfToken,
    };
    const config = () =>
      fetch(new URL("api/app/GetDefaultConfig", url), {
        method: "POST",
        headers,
        body: "{}",
      });
    expect((await config()).status).toBe(200);
    const logout = await fetch(new URL("api/auth/logout", url), { method: "POST", headers });
    expect(logout.status).toBe(200);
    expect((await config()).status).toBe(401);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("persistent API credentials survive restart and revocation denies their next use", async () => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    const owner = "embedded-token-owner";
    app = await startApp(workspace);
    const token = await createE2EAPIToken(workspace, owner);
    await app.stop();
    app = await startApp(workspace, { seed: false });
    const url = app.url;
    const client = new ReleaseWorkflowV1Client(url, token);
    const submit = (key: string) =>
      client.raw("/continuations", {
        method: "POST",
        idempotencyKey: key,
        body: { goal: "prepared", intent: { factInstructions: {} } },
      });
    const before = await submit("before-revocation");
    expect(before.status).toBe(400);
    await expect(before.json()).resolves.toMatchObject({ failure: { Code: "invalid_source" } });

    const call = await appRequests(url);
    const tokens = await call<{ ownerId: string; id: string }[]>("ListAPITokens", {});
    const entry = tokens.find(({ ownerId }) => ownerId === owner);
    expect(Boolean(entry)).toBe(true);
    await call("RevokeAPIToken", { id: entry!.id });
    expect((await submit("after-revocation")).status).toBe(401);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("downloads the active input log with file logging disabled", async () => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { baseURL: "/upbrr/" });
    const call = await appRequests(app.url);
    await prepareInput(call, workspace.sourcePath, "BTN");

    const log = await call<{ DownloadID: string; Coverage: string; Text: string }>("GetInputLog", {
      SourcePath: workspace.sourcePath,
    });
    expect(log.Coverage).toBe("memory");
    const download = await fetch(
      new URL(`api/app/InputLog/${encodeURIComponent(log.DownloadID)}`, app.url),
    );
    expect(download.status).toBe(200);
    expect(download.headers.get("content-disposition")).toMatch(/upbrr-input-[a-f0-9]{24}\.log/);
    const body = await download.text();
    expect(body).toBe(log.Text);
    expect(body.toLowerCase()).toContain(
      `input: ${path.basename(workspace.sourcePath).toLowerCase()}\n`,
    );
    expect(body.toLowerCase()).not.toContain(workspace.sourcePath.toLowerCase());
    expect(body).toContain("Coverage: memory");
    expect(body).toContain("input: opening source");
    expect(body).toContain("input: running operation kind=preparation");
    expect(workspace.fake.counters.trackerUploads).toBe(0);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("serves retained audio plots and downloadable statistics only to the workflow owner", async () => {
  const workspace = await createE2EWorkspace({ audioAnalysis: true });
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { baseURL: "/upbrr/" });
    const owner = await createE2EAPIToken(workspace);
    let client = new ReleaseWorkflowV1Client(app.url, owner);
    const prepare = {
      goal: "prepared",
      intent: { preparation: { SourcePath: workspace.sourcePath } },
    };
    const draftResponse = await client.raw("/continuations", {
      method: "POST",
      idempotencyKey: randomUUID(),
      body: prepare,
    });
    expect(draftResponse.status).toBe(200);
    const { workflow } = (await draftResponse.json()) as ReleaseWorkflowCurrent;
    const continued = await client.raw("/continuations", {
      method: "POST",
      idempotencyKey: randomUUID(),
      body: {
        ...prepare,
        authority: { workflowId: workflow.id, expectedRevision: workflow.revision },
      },
    });
    const prepared = (await client.accepted(continued)) as ReleaseWorkflowCurrent;
    const release = prepared.release!.release;
    const track = release.Media.Tracks.find(({ ID }) => ID === release.Media.PrimaryAudioTrackID)!;
    expect(track).toBeTruthy();
    const response = await client.raw(`/workflows/${workflow.id}/audio-analysis`, {
      method: "POST",
      revision: prepared.workflow.revision,
      idempotencyKey: randomUUID(),
      body: {
        instructions: {
          release: { SourcePath: release.Source.SourcePath, Generation: release.Generation },
          resourceId: track.ResourceID,
          selection: "primary",
          trackIds: [track.ID],
          variants: ["waveform", "spectrogram", "stats"],
          profileVersion: "audio-analysis-v3",
        },
      },
    });
    const { audioAnalysis } = (await client.accepted(response)) as ReleaseWorkflowCurrent;
    expect(audioAnalysis?.status).toBe("completed");
    const analysis = audioAnalysis!;
    const artifacts = analysis.tracks.flatMap(({ artifacts }) => artifacts);
    expect(artifacts.map(({ status, variant }) => [status, variant]).sort()).toEqual([
      ["completed", "spectrogram"],
      ["completed", "stats"],
      ["completed", "waveform"],
    ]);

    await app.stop();
    app = await startApp(workspace, { baseURL: "/upbrr/", seed: false });
    client = new ReleaseWorkflowV1Client(app.url, owner);
    const restored = await client.get(workflow.id);
    expect(restored.status).toBe(200);
    const current = (await restored.json()) as ReleaseWorkflowCurrent;
    expect(current.audioAnalysis?.tracks).toEqual(analysis.tracks);

    const foreign = new ReleaseWorkflowV1Client(
      app.url,
      await createE2EAPIToken(workspace, "foreign-audio-owner"),
    );
    for (const artifact of artifacts) {
      const resource = `/workflows/${workflow.id}/audio-analysis/${analysis.id}/artifacts/${artifact.id}?revision=${analysis.revision}`;
      expect((await foreign.raw(resource)).status).toBe(404);
      const item = await client.raw(resource);
      expect(item.status).toBe(200);
      if (artifact.variant === "stats") {
        expect(item.headers.get("content-type")).toContain("text/plain");
        expect(item.headers.get("content-disposition")).toContain("audio-analysis-stats.txt");
        const stats = await item.text();
        expect(stats).toBe(artifact.text);
        expect(stats).toContain("RMS lev dB");
        expect(stats).toContain("DC offset");
      } else {
        expect(item.headers.get("content-type")).toBe("image/png");
        const bytes = Buffer.from(await item.arrayBuffer());
        expect(bytes.toString("hex", 0, 8)).toBe("89504e470d0a1a0a");
        expect(bytes.readUInt32BE(16)).toBe(artifact.width);
        expect(bytes.readUInt32BE(20)).toBe(artifact.height);
      }
    }
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

async function appRequests(base: string) {
  const auth = await fetch(new URL("api/auth/status", base));
  expect(auth.status).toBe(200);
  const { csrfToken } = (await auth.json()) as { csrfToken: string };
  return async <T>(method: string, body?: unknown, status = 200): Promise<T> => {
    const response = await fetch(new URL(`api/app/${method}`, base), {
      method: body === undefined ? "GET" : "POST",
      headers: {
        "Content-Type": "application/json",
        Origin: new URL(base).origin,
        "X-CSRF-Token": csrfToken,
      },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    expect(response.status, method).toBe(status);
    return response.json() as Promise<T>;
  };
}

test("retains selected media and descriptions through the embedded upload and history routes", async () => {
  const workspace = await createE2EWorkspace();
  workspace.env.UPBRR_E2E_CANCELLATION_STAGE = "screenshots";
  let app: AppServer | undefined;
  let releaseGate: (() => void) | undefined;
  try {
    app = await startApp(workspace);
    const call = await appRequests(app.url);
    let current = await prepareInput(call, workspace.sourcePath, "HDS");
    current = await advance(call, current, "duplicates_decided", { trackerIds: ["HDS"] });
    expect(current.dupes?.status).toBe("completed");

    const capture = {
      media: { screenshotCount: 1, purpose: "final", captureDvdMenus: false },
    } as const;
    releaseGate = workspace.fake.holdWorkflowStage("screenshots");
    const readActive = () => call<ActiveInputSnapshot>("GetActiveInput");
    const before = await readActive();
    const started = await call<ReleaseWorkflowCurrent>("ContinueReleaseWorkflow", {
      authority: { workflowId: current.workflow.id, expectedRevision: current.workflow.revision },
      goal: "media_ready",
      idempotencyKey: randomUUID(),
      intent: { interaction: "interactive", ...capture },
    });
    await expect.poll(() => workspace.fake.workflowStageVisits.length, { timeout: 10_000 }).toBe(1);
    expect(started.operation?.id).toBeTruthy();
    await call("CancelReleaseWorkflowOperation", {
      workflowId: current.workflow.id,
      operationId: started.operation!.id,
    });
    await expect
      .poll(async () => (await readActive()).current?.operation?.status, { timeout: 10_000 })
      .toBe("canceled");
    const canceled = await readActive();
    expect(canceled).toMatchObject({
      inputId: before.inputId,
      sourceVersion: before.sourceVersion,
    });
    expect(canceled.current?.operation?.id).toBe(started.operation?.id);
    expect(canceled.current?.media?.artifacts ?? []).toEqual([]);
    expect(workspace.fake.workflowStageVisits).toEqual(["screenshots"]);
    releaseGate();
    current = await advance(call, canceled.current!, "media_ready", capture);
    expect(current.operation?.id).not.toBe(started.operation?.id);
    const screenshot = current.media?.artifacts.find(({ kind }) => kind === "screenshot");
    expect(screenshot?.id).toBeTruthy();
    await call<ReleaseWorkflowCurrent>("DeleteReleaseWorkflowMedia", {
      workflowId: current.workflow.id,
      expectedRevision: current.workflow.revision,
      idempotencyKey: randomUUID(),
      media: { id: current.media!.id, revision: current.media!.revision },
      artifactIds: [screenshot!.id],
    });
    current = await call<ReleaseWorkflowCurrent>("GetReleaseWorkflow", {
      workflowId: current.workflow.id,
    });
    expect(current.media?.artifacts ?? []).not.toContainEqual(
      expect.objectContaining({ id: screenshot!.id }),
    );
    current = await advance(call, current, "media_ready", capture);
    const recaptured = current.media?.artifacts.find(({ kind }) => kind === "screenshot");
    expect(recaptured?.id).toBeTruthy();

    current = await advance(call, current, "descriptions_ready", {
      descriptions: { options: {}, imageHost: {} },
    });
    expect(JSON.stringify(current.descriptions)).toContain("E2E description fixture.");
    const mediaID = current.media?.id;
    const descriptionsID = current.descriptions?.id;
    const workflowID = current.workflow.id;
    expect(workspace.fake.counters.trackerUploads).toBe(0);

    current = await call<ReleaseWorkflowCurrent>("GetReleaseWorkflow", { workflowId: workflowID });
    expect(current.media?.id).toBe(mediaID);
    expect(current.media?.artifacts).toContainEqual(
      expect.objectContaining({ id: recaptured!.id }),
    );
    expect(current.descriptions?.id).toBe(descriptionsID);
    current = await advance(call, current, "uploaded", { noSeed: false });
    expect(current.uploadResult?.results).toEqual([
      expect.objectContaining({ trackerId: "HDS", status: "completed" }),
    ]);
    expect(workspace.fake.counters.trackerUploads).toBe(1);
    expect(workspace.fake.counters.clientInjections).toBe(1);
    expect(workspace.fake.counters.imageUploads).toBeGreaterThan(0);
    const effects = { ...workspace.fake.counters };
    const history = await call<HistoryOverview>("GetHistoryOverview", {
      SourcePath: workspace.sourcePath,
    });
    expect(history.SourcePath).toBe(workspace.sourcePath);
    expect(history.LatestUploadStatus).toBe("uploaded");
    await advance(call, current, "uploaded", { noSeed: false });
    expect(workspace.fake.counters).toEqual(effects);
  } finally {
    releaseGate?.();
    await app?.stop();
    await workspace.cleanup();
  }
});

test("reviews and uploads ANT TV without shared images or descriptions", async () => {
  const workspace = await createE2EWorkspace({ mediaKind: "tv" });
  let app: AppServer | undefined;
  try {
    const mediaInfo = path.join(workspace.root, "MEDIAINFO.txt");
    await writeFile(mediaInfo, "General\nUnique ID : e2e-unique-id\nVideo\nFormat : AVC\n");
    workspace.env.UPBRR_E2E_MEDIAINFO_PATH = mediaInfo;
    app = await startApp(workspace);
    const call = await appRequests(app.url);
    let current = await prepareInput(call, workspace.sourcePath, "ANT", "AITHER");
    current = await advance(call, current, "duplicates_decided", {
      projectionInstructions: { ANT: { questionnaire: { tags: "drama" } } },
    });
    expect(current.dupes?.status).toBe("completed");
    const ant = current.projections?.projections.find(({ trackerId }) => trackerId === "ANT");
    expect(ant?.readiness).toBe("ready");
    expect(ant?.artifacts).toMatchObject({ screenshotCount: 0, description: false });
    const aither = current.projections?.projections.find(({ trackerId }) => trackerId === "AITHER");
    expect(aither?.readiness).toBe("ineligible");
    expect(aither?.artifacts.description).toBe(true);
    expect(aither?.policyDecisions).toContainEqual(
      expect.objectContaining({ code: "canonical_tv_metadata", blocking: true }),
    );
    expect(current.continuation.availableGoals).toContainEqual(
      expect.objectContaining({ goal: "upload_reviewed", available: true }),
    );

    const uploadIntent = {
      noSeed: true,
      media: { screenshotCount: 0, purpose: "final", captureDvdMenus: false },
      descriptions: { options: {}, imageHost: {} },
    };
    current = await advance(call, current, "dry_run", uploadIntent);
    expect(current.dryRun?.status).toBe("completed");
    expect(current.dryRun?.succeededCount).toBe(1);
    expect(workspace.fake.counters.trackerUploads).toBe(0);

    current = await advance(call, current, "uploaded", uploadIntent);
    expect(current.uploadResult?.results.filter(({ status }) => status === "completed")).toEqual([
      expect.objectContaining({ trackerId: "ANT" }),
    ]);
    expect(workspace.fake.counters).toMatchObject({ trackerUploads: 1, imageUploads: 0 });
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("imports a comparison image staged by the production multipart client", async () => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { baseURL: "/upbrr/" });
    const url = app.url;
    const call = await appRequests(url);
    let current = await prepareInput(call, workspace.sourcePath, "HDS");
    current = await advance(call, current, "duplicates_decided", { trackerIds: ["HDS"] });
    current = await advance(call, current, "media_ready", {
      media: { screenshotCount: 1, purpose: "final", captureDvdMenus: false },
    });
    const { csrfToken } = await (await fetch(new URL("api/auth/status", url))).json();
    // The browser resolves the client's base-path URLs and adds Origin itself.
    const nativeFetch = fetch;
    vi.stubGlobal("window", { __UPBRR_BASE_URL__: "/upbrr/" });
    vi.stubGlobal("fetch", (input: string, init: RequestInit) =>
      nativeFetch(new URL(input, url), {
        ...init,
        headers: { ...init.headers, Origin: new URL(url).origin },
      }),
    );
    const { initializeWebClient } = await import("../src/api/client");
    const { releaseWorkflowClient } = await import("../src/api/app");
    initializeWebClient(csrfToken);
    const png = await readFile(workspace.env.UPBRR_E2E_SCREENSHOT_PATH!);
    const resource = await releaseWorkflowClient.stageMedia(
      current.workflow.id,
      current.workflow.revision,
      new File([png], "01-01-source.png", { type: "image/png" }),
    );
    await releaseWorkflowClient.editComparisons({
      workflowId: current.workflow.id,
      expectedRevision: current.workflow.revision,
      media: { id: current.media!.id, revision: current.media!.revision },
      idempotencyKey: randomUUID(),
      instructions: {
        action: "configure",
        attachments: [{ resource, kind: "comparison", purpose: "comparison", order: 0 }],
        plan: {
          imported: true,
          fingerprint: "",
          mainSourceId: "",
          preferences: { count: 0, darkPercent: 0, motionPercent: 0 },
          reuseMainScreenshots: false,
          rows: [],
          sources: [],
        },
      },
    });
    let edited = current;
    await expect
      .poll(async () => {
        edited = await call<ReleaseWorkflowCurrent>("GetReleaseWorkflow", {
          workflowId: current.workflow.id,
        });
        return edited.operation?.status;
      })
      .not.toMatch(/^(queued|running)$/);
    expect(edited.media?.comparisons?.rows).toMatchObject([
      { id: "1", cells: [{ sourceId: "1", artifactId: resource.id }] },
    ]);
  } finally {
    vi.unstubAllGlobals();
    await app?.stop();
    await workspace.cleanup();
  }
});

async function prepareInput(
  call: Awaited<ReturnType<typeof appRequests>>,
  sourcePath: string,
  ...trackerIds: string[]
) {
  const initial = await call<ActiveInputSnapshot>("GetActiveInput");
  const intent = { preparation: { SourcePath: sourcePath }, trackerIds };
  let opened = await call<ActiveInputSnapshot>("OpenActiveInput", {
    expectedRevision: initial.revision,
    request: { idempotencyKey: randomUUID(), goal: "input_ready", intent },
  });
  await expect
    .poll(
      async () => {
        opened = await call<ActiveInputSnapshot>("GetActiveInput");
        return Boolean(opened.current?.release && opened.current.operation?.status === "completed");
      },
      { timeout: 10_000 },
    )
    .toBeTruthy();
  return opened.current!;
}

async function advance(
  call: Awaited<ReturnType<typeof appRequests>>,
  initial: ReleaseWorkflowCurrent,
  goal: WorkflowGoal,
  intent: object,
) {
  const idempotencyKey = randomUUID();
  let current = initial;
  const read = () =>
    call<ReleaseWorkflowCurrent>("GetReleaseWorkflow", { workflowId: initial.workflow.id });
  for (let transition = 0; transition < 16; transition++) {
    await expect
      .poll(
        async () => {
          current = await read();
          return current.operation?.status;
        },
        { timeout: 15_000 },
      )
      .not.toMatch(/^(queued|running)$/);
    expect(current.operation?.status, JSON.stringify(current.operation?.failures)).not.toBe(
      "failed",
    );

    const revision = current.workflow.revision;
    const next = await call<ReleaseWorkflowCurrent>("ContinueReleaseWorkflow", {
      idempotencyKey,
      authority: { workflowId: current.workflow.id, expectedRevision: revision },
      goal,
      intent: { interaction: "interactive", ...intent },
    });
    if (
      next.workflow.revision === revision &&
      !/^(queued|running)$/.test(next.operation?.status ?? "")
    ) {
      expect(
        next.workflow.requiredActions?.filter(({ status }) => status === "pending") ?? [],
      ).toEqual([]);
      return next;
    }
  }
  throw new Error(`workflow did not settle at ${goal}`);
}

test("serves native HDR evidence and a structural report when a decoded check is unsupported", async () => {
  const workspace = await createE2EWorkspace({ hdrAnalysis: true });
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace, { baseURL: "/upbrr/" });
    const call = await appRequests(app.url);
    const prepared = await prepareInput(call, workspace.sourcePath, "BTN");
    const { Source, Generation } = prepared.release!.release;
    const target = prepared.release!.display.hdrTargets?.find(({ supported }) => supported);
    expect(target?.id).toBeTruthy();

    let current = await call<ReleaseWorkflowCurrent>(
      "AnalyzeReleaseWorkflowHDR",
      {
        workflowId: prepared.workflow.id,
        expectedRevision: prepared.workflow.revision,
        idempotencyKey: randomUUID(),
        instructions: {
          release: { SourcePath: Source.SourcePath, Generation },
          targetIds: [target!.id],
          peakSource: "histogram",
          profileVersion: "hdr-analysis-v2",
          formats: "both",
          decoded: { sceneSync: true, activeArea: false },
        },
      },
      202,
    );
    await expect
      .poll(
        async () => {
          current = await call<ReleaseWorkflowCurrent>("GetReleaseWorkflow", {
            workflowId: prepared.workflow.id,
          });
          return current.hdrAnalysis?.status ?? "running";
        },
        { timeout: 30_000 },
      )
      .toBe("partial");

    const analysis = current.hdrAnalysis!;
    const artifacts = analysis.targets.flatMap(({ artifacts }) => artifacts ?? []);
    const reports = artifacts.filter(({ mime }) => mime === "application/json");
    const images = artifacts.filter(({ mime }) => mime === "image/png");
    expect(reports).toHaveLength(1);
    expect(images).toHaveLength(2);
    for (const artifact of [...images, ...reports]) {
      const params = new URLSearchParams({
        workflowId: current.workflow.id,
        analysisId: analysis.id,
        analysisRevision: String(analysis.revision),
        artifactId: artifact.id,
      });
      const response = await fetch(
        new URL(`api/app/release-workflow-hdr-analysis?${params}`, app.url),
      );
      expect(response.status).toBe(200);
      expect(response.headers.get("content-type")).toContain(artifact.mime);
      if (artifact.mime === "application/json") {
        expect(response.headers.get("content-disposition")).toContain("hdr-analysis.json");
        const report = await response.json();
        expect(report).toMatchObject({
          status: "partial",
          formats: [{ state: "complete" }, { state: "complete" }],
          decoded: [expect.objectContaining({ state: "unsupported" })],
        });
        expect(JSON.stringify(report)).not.toContain(workspace.sourcePath);
      } else {
        const bytes = Buffer.from(await response.arrayBuffer());
        expect(bytes.readUInt32BE(16)).toBe(artifact.width);
        expect(bytes.readUInt32BE(20)).toBe(artifact.height);
      }
    }
    expect(workspace.fake.counters.imageUploads).toBe(0);
    expect(workspace.fake.counters.trackerUploads).toBe(0);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});

test("persisted description settings drive the embedded preview after restarting", async () => {
  const workspace = await createE2EWorkspace();
  let app: AppServer | undefined;
  try {
    app = await startApp(workspace);
    let call = await appRequests(app.url);
    const config = JSON.parse(await call<string>("GetConfig"));
    const before = config.Description;
    const draft = {
      ...before,
      AudioPlotsLabel: "Example audio evidence",
      HDRPlotsLabel: "Example HDR evidence",
      TrackerSectionOrders: {
        ...before.TrackerSectionOrders,
        AITHER: ["hdr_plots", "audio_plots", "template"],
      },
    };
    const preview = (settings: object) =>
      call<string>("PreviewDescriptionDefaults", { tracker: "AITHER", draft: settings });
    const draftPreview = await preview(draft);
    expect(draftPreview).toContain("Sample release notes");
    expect(draftPreview).toMatch(/Example HDR evidence[\s\S]*Example audio evidence/);
    const unchanged = JSON.parse(await call<string>("GetConfig"));
    expect(unchanged.Description).toEqual(before);
    await call("SaveConfig", { Payload: JSON.stringify({ ...config, Description: draft }) });
    await app.stop();

    app = await startApp(workspace, { seed: false });
    call = await appRequests(app.url);
    const restored = JSON.parse(await call<string>("GetConfig"));
    expect(restored.Description).toMatchObject({
      AudioPlotsLabel: draft.AudioPlotsLabel,
      HDRPlotsLabel: draft.HDRPlotsLabel,
      TrackerSectionOrders: { AITHER: draft.TrackerSectionOrders.AITHER },
    });
    expect(await preview(restored.Description)).toMatch(
      /Example HDR evidence[\s\S]*Example audio evidence/,
    );
    expect(workspace.fake.counters.imageUploads).toBe(0);
  } finally {
    await app?.stop();
    await workspace.cleanup();
  }
});
