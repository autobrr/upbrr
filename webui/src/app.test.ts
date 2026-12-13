// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { createElement } from "react";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "./app";
import { setAppRequestHandlerForTests } from "./api/client";
import type { ApplicationInfo, MetadataPreview, TrackerCatalog } from "./types";
import { emptyExternalIdentity } from "./utils/canonicalIdentity";
import { sourcePathHistoryStorageKey } from "./utils/inputHistory";
import { AppearanceProvider } from "./themes/provider";
import type { ActiveInputSnapshot, ReleaseWorkflowCurrent } from "./api/generated/release-workflow";

const storedValues = new Map<string, string>();
const localStorageStub: Storage = {
  get length() {
    return storedValues.size;
  },
  clear: () => storedValues.clear(),
  getItem: (key) => storedValues.get(key) ?? null,
  key: (index) => Array.from(storedValues.keys())[index] ?? null,
  removeItem: (key) => storedValues.delete(key),
  setItem: (key, value) => storedValues.set(key, value),
};

beforeEach(() => {
  window.history.replaceState(null, "", "/");
  Object.defineProperty(document.defaultView, "localStorage", {
    configurable: true,
    value: localStorageStub,
  });
});

afterEach(() => {
  cleanup();
  setAppRequestHandlerForTests(null);
  localStorageStub.clear();
});

const trackerCatalog = (): TrackerCatalog => ({
  entries: ["AITHER", "BLU"].map((name) => ({
    name,
    family: "unit3d",
    baseURL: `https://${name.toLowerCase()}.example.invalid`,
    uploadContentMode: "description",
    configured: true,
    default: true,
    fields: [{ key: "APIKey", yamlKey: "api_key", default: "", activation: true }],
  })),
  unsupported: [],
});

const applicationInfo = (overrides: Partial<ApplicationInfo> = {}): ApplicationInfo => ({
  version: "dev",
  buildIdentifier: "abcdef123456",
  buildTime: "2026-09-20T01:02:03Z",
  dependencies: [],
  goVersion: "go1.26.4",
  goos: "windows",
  goarch: "amd64",
  uptime: "1s",
  uptimeSeconds: 1,
  dvdMenuEngine: {
    EngineVersion: "phase0a-1",
    SchemaVersion: 1,
    SupportedFeatures: [],
    FFmpegVersion: "ffmpeg version example",
    FFmpegDVDVideo: true,
    MissingFFmpegOptions: [],
  },
  dvdMenuCapabilityStatus: "available",
  dvdMenuCapabilityMessage: "Compatible FFmpeg dvdvideo menu support detected.",
  ...overrides,
});

const metadataPreview = (sourcePath: string): MetadataPreview => ({
  SourcePath: sourcePath,
  TrackerName: "",
  ReleaseName: "Example.Release.2026.1080p-GRP",
  ReleaseNameOverrides: {},
  Release: { SourcePath: sourcePath, Generation: 1 },
  Identity: { ...emptyExternalIdentity(sourcePath), Generation: 1 },
  Display: { ReleaseName: "Example.Release.2026.1080p-GRP", Providers: [] },
  Bluray: null,
  Diagnostics: [],
  TrackerData: [],
  TrackerRuleFailures: {},
});

describe("App shell", () => {
  it.each([
    {
      name: "release tag",
      info: applicationInfo({ version: "v1.2.3", buildIdentifier: "abcdef123456" }),
      expected: "v1.2.3",
    },
    {
      name: "development revision",
      info: applicationInfo({ buildIdentifier: "abcdef123456-dirty" }),
      expected: "abcdef123456-dirty (2026-09-20)",
    },
    {
      name: "development revision without a build date",
      info: applicationInfo({ buildIdentifier: "abcdef123456", buildTime: "" }),
      expected: "abcdef123456",
    },
  ])("shows the $name and project links in the desktop footer", async ({ info, expected }) => {
    setAppRequestHandlerForTests(async (method) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "GetApplicationInfo") return info;
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      if (method === "ListTrackerCatalog") return trackerCatalog();
      throw new Error(`unexpected app request: ${method}`);
    });

    render(createElement(App));

    expect(await screen.findByTitle(expected)).toBeVisible();
    expect(screen.getByRole("link", { name: "Open the autobrr Discord" })).toHaveAttribute(
      "href",
      "https://discord.autobrr.com",
    );
    expect(screen.getByRole("link", { name: "Open autobrr/upbrr on GitHub" })).toHaveAttribute(
      "href",
      "https://github.com/autobrr/upbrr",
    );
  });

  it.each([false, true])("shows the process testing banner with liveTest=%s", async (liveTest) => {
    setAppRequestHandlerForTests(async (method) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "GetApplicationInfo") {
        return applicationInfo({
          testRuntime: liveTest
            ? {
                mode: "live_test",
                runId: "test-run",
                trackerSubmissionAllowed: false,
                clientMutationAllowed: false,
                imageUploadsRequireJournal: true,
                imageUploadLimit: 0,
                trackerSubmission: {
                  requestsDenied: 0,
                  mutationCallsDenied: 0,
                  remoteCallsStarted: 0,
                  remoteCallsSucceeded: 0,
                },
                clientMutation: {
                  requestsDenied: 0,
                  mutationCallsDenied: 0,
                  remoteCallsStarted: 0,
                  remoteCallsSucceeded: 0,
                },
              }
            : undefined,
        });
      }
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      if (method === "GetTrackerCatalog") return trackerCatalog();
      throw new Error(`unexpected app request: ${method}`);
    });
    render(createElement(App));
    await screen.findByRole("heading", { name: "Build Release Name" });
    await waitFor(() =>
      expect(screen.queryByText("Checking runtime capabilities…")).not.toBeInTheDocument(),
    );
    expect(screen.queryByText("Live testing active") !== null).toBe(liveTest);
    if (liveTest) {
      expect(screen.getByText("Run: test-run")).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Settings" }));
      expect(screen.getByText("Live testing active")).toBeInTheDocument();
    }
  });

  it("shows a recoverable capability error while keeping preparation available", async () => {
    setAppRequestHandlerForTests(async (method) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      if (method === "GetTrackerCatalog") return trackerCatalog();
      throw new Error("unavailable");
    });
    render(createElement(App));
    expect(
      await screen.findByText(
        "Runtime capabilities could not be loaded. Uploads are disabled; reload to try again.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Build Release Name" })).toBeInTheDocument();
  });

  it("composes the release session and renders input routing", async () => {
    setAppRequestHandlerForTests(async (method) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      throw new Error(`unexpected app request: ${method}`);
    });

    render(createElement(App));

    expect(await screen.findByRole("heading", { name: "Build Release Name" })).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("button", { name: "Dupe Check" })).toBeDisabled());
  });

  it("opens History input at its pending correction review before a release exists", async () => {
    const sourcePath = "C:\\media\\Saved.Review.2026.mkv";
    const current: ReleaseWorkflowCurrent = {
      continuation: { lifecycle: "waiting", disposition: "none", refs: {}, availableGoals: [] },
      workflow: {
        id: "workflow-saved-review",
        revision: 2,
        status: "blocked",
        factInstructions: { id: "facts-saved-review", revision: 1 },
        createdAt: "2026-08-05T00:00:00Z",
        updatedAt: "2026-08-05T00:00:00Z",
        requiredActions: [
          {
            id: "action-saved-review",
            kind: "confirm_corrections",
            status: "pending",
            workflowRevision: 2,
            createdAt: "2026-08-05T00:00:00Z",
            prompt: "Review saved corrections.",
            correctionConfirmation: {
              revision: 3,
              fields: ["metadata.title"],
              previousBindings: {},
              currentBinding: {
                category: "movie",
                sourceFingerprint: "source-changed",
                providerIds: { imdbId: 0, tmdbId: 222, tvdbId: 0, tvmazeId: 0, malId: 0 },
              },
            },
          },
        ],
      },
      corrections: {
        revision: 3,
        corrections: {
          version: 1,
          identity: {},
          releaseName: {},
          metadata: { Title: "Saved title" },
          staleContentFields: ["metadata.title"],
        },
      },
    };
    let snapshot: ActiveInputSnapshot = { state: "empty", revision: 0 };
    setAppRequestHandlerForTests(async (method) => {
      if (method === "GetActiveInput") return snapshot;
      if (method === "GetApplicationInfo") return applicationInfo();
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      if (method === "ListTrackerCatalog") return trackerCatalog();
      if (method === "ListInputHistory")
        return { Entries: [{ SourcePath: sourcePath, ReleaseTitle: "Saved review" }] };
      if (method === "GetHistoryOverview")
        return { SourcePath: sourcePath, ReleaseTitle: "Saved review" };
      if (method === "OpenActiveInput") {
        snapshot = {
          state: "active",
          revision: 1,
          inputId: "input-review",
          sourceVersion: "source-one",
          sourcePath,
          current,
        };
        return snapshot;
      }
      if (method === "ContinueReleaseWorkflow") return current;
      throw new Error(`unexpected app request: ${method}`);
    });
    render(createElement(App));
    fireEvent.click(await screen.findByRole("button", { name: "History" }));
    const open = await screen.findByRole("button", { name: "Open input" });
    await waitFor(() => expect(open).toBeEnabled());
    fireEvent.click(open);
    expect(await screen.findByRole("region", { name: "Saved values need review" })).toBeVisible();
    expect(screen.getByLabelText("Source path")).toHaveValue(sourcePath);
    expect(window.location.pathname).toBe("/input");
    expect(screen.queryByText(/Input could not be opened/)).not.toBeInTheDocument();
  });

  it("returns from Appearance to the main Settings section via the sidebar", async () => {
    setAppRequestHandlerForTests(async (method) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      if (method === "ListTrackerCatalog") return trackerCatalog();
      if (method === "GetApplicationInfo") return applicationInfo();
      throw new Error(`unexpected app request: ${method}`);
    });

    render(createElement(AppearanceProvider, null, createElement(App)));
    fireEvent.click(await screen.findByRole("button", { name: "Appearance" }));
    expect(await screen.findByRole("heading", { name: "Appearance" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /^Settings$/ }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: /^General$/ })).toHaveAttribute(
        "aria-pressed",
        "true",
      ),
    );
    expect(screen.getByRole("button", { name: /^Settings$/ })).toHaveAttribute(
      "aria-current",
      "page",
    );
  });

  it("opens folders separately from selecting them", async () => {
    const browse = vi.fn(async (path: string) => ({
      scope: path ? "directory" : "roots",
      currentPath: path,
      parentPath: path ? "C:\\media" : "",
      mode: "folder" as const,
      entries: !path
        ? [
            {
              name: "media",
              path: "C:\\media",
              isDir: true,
              size: 0,
              modifiedAt: "2026-01-01T00:00:00Z",
            },
          ]
        : path === "C:\\media\\Example"
          ? []
          : [
              {
                name: "Example",
                path: "C:\\media\\Example",
                isDir: true,
                size: 0,
                modifiedAt: "2026-01-01T00:00:00Z",
              },
            ],
    }));
    setAppRequestHandlerForTests(async (method, body) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      if (method === "BrowseDirectory") return browse((body as { path: string }).path);
      throw new Error(`unexpected app request: ${method}`);
    });

    render(createElement(App));
    (await screen.findByRole("button", { name: "Browse folder" })).click();

    expect(await screen.findByRole("dialog", { name: "Host browser" })).toBeInTheDocument();
    await waitFor(() => expect(browse).toHaveBeenCalledWith(""));
    expect(await screen.findByText("All browse roots")).toBeInTheDocument();
    screen.getByRole("button", { name: "Open media" }).click();
    expect(await screen.findByText("C:\\media")).toBeInTheDocument();
    expect(await screen.findByText("[DIR] Example")).toBeInTheDocument();
    expect(screen.queryByText("C:\\media\\Example")).not.toBeInTheDocument();
    expect(browse).toHaveBeenCalledTimes(2);

    screen.getByRole("button", { name: "Open Example" }).click();
    await waitFor(() => expect(browse).toHaveBeenLastCalledWith("C:\\media\\Example"));
    expect(screen.getByLabelText("Source path")).toHaveValue("");
    expect(await screen.findByText("C:\\media\\Example")).toBeInTheDocument();

    screen.getByRole("button", { name: "Select folder" }).click();
    await waitFor(() =>
      expect(screen.getByLabelText("Source path")).toHaveValue("C:\\media\\Example"),
    );
  });

  it("starts with a blank source draft while retaining source history", async () => {
    localStorageStub.setItem(
      sourcePathHistoryStorageKey,
      JSON.stringify([{ path: "C:\\media\\Previously.Used.mkv", mode: "file" }]),
    );
    setAppRequestHandlerForTests(async (method) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
      throw new Error(`unexpected app request: ${method}`);
    });

    render(createElement(App));

    const sourceInput = await screen.findByLabelText("Source path");
    fireEvent.focus(sourceInput);
    expect(await screen.findByText("C:\\media\\Previously.Used.mkv")).toBeInTheDocument();
    expect(sourceInput).toHaveValue("");
  });

  it.each(["active", "recovering"] as const)(
    "limits Upload navigation to an earlier client retry while the input is %s",
    async (state) => {
      const sourcePath = "C:\\media\\Example.Release.2026.mkv";
      const reason = "Prepare at least one eligible tracker description first.";
      const retry = vi.fn();
      const current = {
        continuation: {
          lifecycle: "waiting",
          disposition: "none",
          refs: {},
          availableGoals: [
            {
              goal: "upload_reviewed",
              available: false,
              reasonCode: "descriptions_required",
              reason,
            },
          ],
          trackerOutcomes: [{ trackerId: "BLU", uploadEligibility: "eligible" }],
        },
        workflow: {
          id: "workflow-client-retry",
          revision: 7,
          status: "blocked",
          factInstructions: { id: "facts-client-retry", revision: 1 },
          createdAt: "2026-08-05T00:00:00Z",
          updatedAt: "2026-08-05T00:00:00Z",
        },
        clientRetryResults: [
          {
            id: "earlier-result",
            revision: 5,
            status: "partial",
            results: [
              {
                trackerId: "AITHER",
                status: "partial",
                submissionStatus: "completed",
                clientInjectionStatus: "failed",
                clientFailureCode: "client_injection_failed",
              },
            ],
          },
        ],
      } as unknown as ReleaseWorkflowCurrent;
      setAppRequestHandlerForTests(async (method, body) => {
        if (method === "GetActiveInput")
          return {
            state,
            revision: 1,
            inputId: "input-client-retry",
            sourceVersion: "source-one",
            sourcePath,
            current,
          };
        if (method === "GetApplicationInfo") return applicationInfo();
        if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
        if (method === "ListTrackerCatalog") return trackerCatalog();
        if (method === "RetryReleaseWorkflowClientInjection") {
          retry(body);
          return current;
        }
        throw new Error(`unexpected app request: ${method}`);
      });
      render(createElement(App));
      const upload = await screen.findByRole("button", { name: "Upload" });
      if (state === "recovering") {
        await waitFor(() =>
          expect(upload).toHaveAttribute("title", "Resolve recovery actions first."),
        );
        expect(upload).toBeDisabled();
        return;
      }
      await waitFor(() => expect(upload).toBeEnabled());
      fireEvent.click(upload);

      const retryButton = await screen.findByRole("button", {
        name: "Retry client injection (AITHER)",
      });
      expect(screen.getByText(reason)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Run dry run" })).toBeDisabled();
      expect(screen.getByRole("button", { name: "Start upload" })).toBeDisabled();
      expect(screen.queryByRole("button", { name: "Retry failed uploads" })).toBeNull();
      await waitFor(() => expect(retryButton).toBeEnabled());
      fireEvent.click(retryButton);
      await waitFor(() =>
        expect(retry).toHaveBeenCalledExactlyOnceWith(
          expect.objectContaining({
            workflowId: "workflow-client-retry",
            retry: {
              result: { id: "earlier-result", revision: 5 },
              trackerIds: ["AITHER"],
            },
          }),
        ),
      );
    },
  );

  it.each(["current_and_detached", "two_detached"] as const)(
    "retries the earlier BETA client injection when ALPHA remains failed (%s)",
    async (mode) => {
      const retry = vi.fn();
      const sourcePath = "/media/Example.Movie.2026.1080p-GRP.mkv";
      const alphaResult = {
        id: "alpha-result",
        revision: 6,
        status: "partial",
        results: [
          {
            trackerId: "ALPHA",
            status: "partial",
            submissionStatus: "completed",
            clientInjectionStatus: "failed",
            clientFailureCode: "client_injection_failed",
          },
        ],
      };
      const betaResult = {
        id: "beta-result",
        revision: 3,
        status: "partial",
        results: [
          {
            trackerId: "BETA",
            status: "partial",
            submissionStatus: "completed",
            clientInjectionStatus: "failed",
            clientFailureCode: "client_injection_failed",
          },
        ],
      };
      const current = {
        continuation: {
          availableGoals: [
            { goal: "upload_reviewed", available: false, reasonCode: "descriptions_required" },
          ],
          trackerOutcomes: [{ trackerId: "ALPHA", uploadEligibility: "eligible" }],
        },
        workflow: {
          id: "workflow-multi-client-retry",
          revision: 8,
          status: "blocked",
          factInstructions: { id: "facts-multi-client-retry", revision: 1 },
          createdAt: "2026-08-05T00:00:00Z",
          updatedAt: "2026-08-05T00:00:00Z",
        },
        ...(mode === "current_and_detached"
          ? { uploadResult: alphaResult, clientRetryResults: [betaResult] }
          : { clientRetryResults: [alphaResult, betaResult] }),
      } as unknown as ReleaseWorkflowCurrent;
      setAppRequestHandlerForTests(async (method, body) => {
        if (method === "GetActiveInput")
          return {
            state: "ready",
            revision: 1,
            inputId: "input-multi-client-retry",
            sourceVersion: "source-one",
            sourcePath,
            current,
          };
        if (method === "GetApplicationInfo") return applicationInfo();
        if (method === "GetConfig" || method === "GetDefaultConfig") return "{}";
        if (method === "ListTrackerCatalog") return trackerCatalog();
        if (method === "RetryReleaseWorkflowClientInjection") {
          retry(body);
          return current;
        }
        throw new Error(`unexpected app request: ${method}`);
      });
      render(createElement(App));
      const upload = await screen.findByRole("button", { name: "Upload" });
      await waitFor(() => expect(upload).toBeEnabled());
      fireEvent.click(upload);

      const betaRetryButton = await screen.findByRole("button", {
        name: "Retry client injection (BETA)",
      });
      expect(screen.getByRole("button", { name: "Retry client injection (ALPHA)" })).toBeEnabled();
      await waitFor(() => expect(betaRetryButton).toBeEnabled());
      fireEvent.click(betaRetryButton);
      await waitFor(() =>
        expect(retry).toHaveBeenCalledExactlyOnceWith(
          expect.objectContaining({
            workflowId: "workflow-multi-client-retry",
            retry: {
              result: { id: "beta-result", revision: 3 },
              trackerIds: ["BETA"],
            },
          }),
        ),
      );
    },
  );

  it("selects configured default trackers for each fresh release session", async () => {
    let workflowSequence = 0;
    let sourcePath = "";
    const workflows = new Map<string, ReleaseWorkflowCurrent>();
    const workflowCurrent = (
      workflowID: string,
      revision: number,
      selected = false,
    ): ReleaseWorkflowCurrent => ({
      continuation: {
        lifecycle: selected ? "ready" : "waiting",
        disposition: "none",
        refs: {},
        availableGoals: (
          [
            "prepared",
            "trackers_assessed",
            "duplicates_decided",
            "media_ready",
            "descriptions_ready",
            "upload_reviewed",
            "dry_run",
            "uploaded",
          ] as const
        ).map((goal) => ({ goal, available: selected })),
      },
      workflow: {
        id: workflowID,
        revision,
        factInstructions: { id: `${workflowID}-facts`, revision: 1 },
        ...(selected ? { selection: { id: `${workflowID}-selection`, revision } } : {}),
        status: selected ? "active" : "draft",
        createdAt: "2026-07-20T00:00:00Z",
        updatedAt: "2026-07-20T00:00:00Z",
      },
      ...(selected
        ? {
            selection: {
              id: `${workflowID}-selection`,
              workflowId: workflowID,
              revision,
              catalog: { id: `${workflowID}-catalog`, revision },
              runtime: { id: `${workflowID}-runtime`, revision },
              trackerIds: ["AITHER", "BLU"],
              fingerprint: "0".repeat(64),
              createdAt: "2026-07-20T00:00:00Z",
            },
          }
        : {}),
    });
    setAppRequestHandlerForTests(async (method, body) => {
      if (method === "GetActiveInput") return { state: "empty", revision: 0 };
      if (method === "ListTrackerCatalog") return trackerCatalog();
      if (method === "GetDefaultConfig") return "{}";
      if (method === "GetConfig") {
        return JSON.stringify({
          Trackers: {
            DefaultTrackers: ["AITHER", "BLU"],
            Trackers: {
              AITHER: { APIKey: "configured" },
              BLU: { APIKey: "configured" },
            },
          },
        });
      }
      if (method === "OpenActiveInput") {
        const open = body as {
          expectedRevision: number;
          request: { intent: { preparation?: { SourcePath: string } } };
        };
        workflowSequence += 1;
        const created = workflowCurrent(`workflow-${workflowSequence}`, 1);
        workflows.set(created.workflow.id, created);
        const openedSource = open.request.intent.preparation?.SourcePath || "";
        return {
          state: "active",
          revision: open.expectedRevision + 1,
          inputId: openedSource,
          sourceVersion: openedSource,
          current: created,
        };
      }
      if (method === "ContinueReleaseWorkflow") {
        const command = body as {
          authority: { workflowId: string };
          intent: { preparation?: { SourcePath: string } };
        };
        const retained = workflows.get(command.authority.workflowId);
        if (retained?.release) return retained;
        sourcePath = command.intent.preparation?.SourcePath || "";
        const current = workflowCurrent(command.authority.workflowId, 2);
        const value = metadataPreview(sourcePath);
        const prepared = {
          ...current,
          workflow: {
            ...current.workflow,
            release: { id: `${command.authority.workflowId}-release`, revision: 2 },
            status: "active",
          },
          release: {
            id: `${command.authority.workflowId}-release`,
            workflowId: command.authority.workflowId,
            revision: 2,
            factInstructions: current.workflow.factInstructions,
            release: {
              Generation: value.Release.Generation,
              Source: { SourcePath: sourcePath, Classification: { DiscType: "" }, Entries: [] },
              Naming: { ReleaseName: value.ReleaseName },
              Identity: value.Identity,
              ProviderMetadata: { Bluray: value.Bluray },
            },
            display: { ...value.Display, TrackerData: value.TrackerData },
            diagnostics: value.Diagnostics,
            fingerprint: "1".repeat(64),
            createdAt: "2026-07-20T00:00:00Z",
          },
        } as unknown as ReleaseWorkflowCurrent;
        workflows.set(prepared.workflow.id, prepared);
        return prepared;
      }
      throw new Error(`unexpected app request: ${method}`);
    });

    render(createElement(App));
    await waitFor(() =>
      expect(screen.queryByText("Checking runtime capabilities…")).not.toBeInTheDocument(),
    );
    const sourceInput = await screen.findByLabelText("Source path");
    fireEvent.change(sourceInput, { target: { value: "C:\\media\\Example.Release.2026.mkv" } });
    fireEvent.click(screen.getByRole("button", { name: "Fetch metadata" }));

    expect(await screen.findByText("2/2")).toBeInTheDocument();
    const aither = screen.getByRole("checkbox", { name: "AITHER" });
    expect(aither).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "BLU" })).toBeChecked();

    fireEvent.click(aither);
    expect(aither).not.toBeChecked();

    fireEvent.change(sourceInput, { target: { value: "C:\\media\\Next.Release.2026.mkv" } });
    fireEvent.click(screen.getByRole("button", { name: "Fetch metadata" }));
    await waitFor(() => expect(screen.getByRole("checkbox", { name: "AITHER" })).toBeChecked());
  });
});
