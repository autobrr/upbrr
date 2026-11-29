// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import type {
  ApplicationInfo,
  ProviderSearchResult,
  BrowseDirectoryRequest,
  BrowseDirectoryResponse,
  HistoryEntry,
  HistoryOverview,
  ConfigMap,
  ImageHostPolicyMetadata,
  TrackerAuthCapability,
  TrackerAuthLoginRequest,
  TrackerAuthStatus,
  TrackerCatalog,
} from "../types";
import type {
  ActiveInputSnapshot,
  AnalyzeReleaseWorkflowHDRRequest,
  AnalyzeReleaseWorkflowAudioRequest,
  AttachReleaseWorkflowMediaRequest,
  CancelReleaseWorkflowRequest,
  ContinueReleaseWorkflowRequest,
  DeleteReleaseWorkflowMediaRequest,
  FramePreview,
  EditReleaseWorkflowComparisonsRequest,
  DiscoverReleaseWorkflowComparisonSourceRequest,
  ComparisonSourceDiscovery,
  InvalidateReleaseWorkflowTrackersRequest,
  MediaPlan,
  OpenActiveInputRequest,
  CancelActiveInputOpenRequest,
  Operation,
  PreviewReleaseWorkflowFrameRequest,
  ReconcileActiveInputRequest,
  RecoverLegacyActiveInputRequest,
  ReleaseActiveInputRequest,
  ReleaseWorkflowCurrent,
  RemoveReleaseWorkflowHostedImagesRequest,
  ReorderReleaseWorkflowMediaRequest,
  ResetReleaseWorkflowDescriptionOverrideRequest,
  RetryReleaseWorkflowClientInjectionRequest,
  RetryReleaseWorkflowImageHostRequest,
  RetryReleaseWorkflowUploadRequest,
  SaveReleaseWorkflowDescriptionOverrideRequest,
  SetReleaseWorkflowMediaSelectionRequest,
  SetReleaseWorkflowAudioAnalysisEnabledRequest,
  SetReleaseWorkflowHDRAnalysisEnabledRequest,
  SelectReleaseWorkflowHDRComparisonRequest,
  UploadReleaseWorkflowImagesRequest,
  WorkflowResourceRef,
} from "./generated/release-workflow";
import { requestApp, requestAppForm, requestAppGet, withBasePath } from "./client";

type LogEntry = {
  ID: number;
  Time: string;
  Level: string;
  Message: string;
};

type ConfigImportResult = { message: string; warnings: string[] };

/** Selects one integration in the editable Settings configuration. */
export type ConnectionTestTarget = Readonly<{ kind: string; instance?: string }>;

/** Fixed server guidance; remote response bodies and credentials are never returned. */
export type ConnectionTestResult = Readonly<{ code: string; message: string }>;

/** Workflow projection families affected by the effective configuration change. */
export type ConfigImpact =
  | "provider"
  | "trackers"
  | "description"
  | "screenshot_selection"
  | "screenshot_capture"
  | "image_hosting"
  | "client_injection"
  | "presentation";

/** Safe activation-stage identifiers; underlying candidate data and errors stay on the server. */
export type ConfigActivationFailureCode =
  | "normalize"
  | "validate_stored"
  | "validate_runtime"
  | "build"
  | "cookies"
  | "persist";

/** Pollable saved-config activation state; pending or failed candidates do not replace the active generation. */
export type ConfigActivation = Readonly<{
  status: "active" | "pending" | "failed";
  activeGeneration: number;
  pendingGeneration?: number;
  activationId?: string;
  failureCode?: ConfigActivationFailureCode;
  impacts: readonly ConfigImpact[];
  updatedAt: string;
}>;

export type APITokenScope = "workflow:read" | "workflow:write" | "workflow:execute";

export type APITokenRecord = Readonly<{
  id: string;
  name: string;
  ownerId: string;
  scopes: APITokenScope[];
  createdAt: string;
  revokedAt?: string;
}>;

export type CreatedAPIToken = Readonly<{
  record: APITokenRecord;
  token: string;
}>;

const maxCookieImportContentBytes = 1024 * 1024;
const encodedTextByteLength = (value: string) => new TextEncoder().encode(value).length;

const selectTextFile = (accept: string) =>
  new Promise<{ name: string; content: string }>((resolve, reject) => {
    const input = document.createElement("input");
    input.type = "file";
    input.accept = accept;
    input.onchange = () => {
      const file = input.files?.[0];
      if (!file) {
        resolve({ name: "", content: "" });
        return;
      }
      const reader = new FileReader();
      reader.onload = () => resolve({ name: file.name, content: reader.result as string });
      reader.onerror = () => reject(reader.error);
      reader.readAsText(file);
    };
    input.addEventListener("cancel", () => resolve({ name: "", content: "" }));
    input.click();
  });

/** Host filesystem browsing exposed through the authenticated WebUI route. */
export const hostBrowser = {
  /** Lists or searches authorized roots; cancellation includes response reads, auth refresh and retry. */
  list: (request: BrowseDirectoryRequest, signal?: AbortSignal) =>
    requestApp<BrowseDirectoryResponse>("BrowseDirectory", request, { signal }),
};

/** Application build and runtime capability information. */
export const applicationClient = {
  getInfo: (signal?: AbortSignal) =>
    requestApp<ApplicationInfo>("GetApplicationInfo", undefined, { signal }),
};

/** Inspects titles without selecting IDs or changing prepared facts. */
export const providerSearchClient = {
  search: (query: string, category: string, signal: AbortSignal) =>
    requestApp<ProviderSearchResult>(
      "SearchProviderCandidates",
      { Query: query, Category: category },
      { signal },
    ),
};

/** Persistent public API bearer-token management for authenticated WebUI operators. */
export const apiTokenClient = {
  list: (signal?: AbortSignal) =>
    requestApp<APITokenRecord[]>("ListAPITokens", undefined, { signal }),
  create: (name: string, ownerId: string, scopes: APITokenScope[]) =>
    requestApp<CreatedAPIToken>("CreateAPIToken", { name, ownerId, scopes }),
  revoke: (id: string) => requestApp<void>("RevokeAPIToken", { id }),
};

/** Authoritative owner-scoped release workflow commands and snapshots. */
export const releaseWorkflowClient = {
  continue: (request: ContinueReleaseWorkflowRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("ContinueReleaseWorkflow", request, { signal }),
  current: (workflowID: string, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>(
      "GetReleaseWorkflow",
      { workflowId: workflowID },
      { signal },
    ),
  analyzeHDR: (command: AnalyzeReleaseWorkflowHDRRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("AnalyzeReleaseWorkflowHDR", command, { signal }),
  selectHDRComparison: (command: SelectReleaseWorkflowHDRComparisonRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("SelectReleaseWorkflowHDRComparison", command, { signal }),
  setHDRAnalysisEnabled: (
    command: SetReleaseWorkflowHDRAnalysisEnabledRequest,
    signal?: AbortSignal,
  ) =>
    requestApp<ReleaseWorkflowCurrent>("SetReleaseWorkflowHDRAnalysisEnabled", command, { signal }),
  hdrAnalysisURL: (
    workflowID: string,
    analysisID: string,
    analysisRevision: number,
    artifactID: string,
  ) => {
    const query = new URLSearchParams({
      workflowId: workflowID,
      analysisId: analysisID,
      analysisRevision: String(analysisRevision),
      artifactId: artifactID,
    });
    return withBasePath(`/api/app/release-workflow-hdr-analysis?${query.toString()}`);
  },
  analyzeAudio: (command: AnalyzeReleaseWorkflowAudioRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("AnalyzeReleaseWorkflowAudio", command, { signal }),
  setAudioAnalysisEnabled: (
    command: SetReleaseWorkflowAudioAnalysisEnabledRequest,
    signal?: AbortSignal,
  ) =>
    requestApp<ReleaseWorkflowCurrent>("SetReleaseWorkflowAudioAnalysisEnabled", command, {
      signal,
    }),
  audioAnalysisURL: (
    workflowID: string,
    analysisID: string,
    analysisRevision: number,
    artifactID: string,
  ) => {
    const query = new URLSearchParams({
      workflowId: workflowID,
      analysisId: analysisID,
      analysisRevision: String(analysisRevision),
      artifactId: artifactID,
    });
    return withBasePath(`/api/app/release-workflow-audio-analysis?${query.toString()}`);
  },
  setMediaSelection: (command: SetReleaseWorkflowMediaSelectionRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("SetReleaseWorkflowMediaSelection", command, { signal }),
  deleteMedia: (command: DeleteReleaseWorkflowMediaRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("DeleteReleaseWorkflowMedia", command, { signal }),
  reorderMedia: (command: ReorderReleaseWorkflowMediaRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("ReorderReleaseWorkflowMedia", command, { signal }),
  mediaPlan: (workflowID: string, signal?: AbortSignal) =>
    requestApp<MediaPlan>("GetReleaseWorkflowMediaPlan", { workflowId: workflowID }, { signal }),
  previewFrame: (
    command: PreviewReleaseWorkflowFrameRequest,
    signal?: AbortSignal,
    startingPreviewID?: string,
  ) =>
    requestApp<FramePreview>(
      "PreviewReleaseWorkflowFrame" +
        (startingPreviewID ? "?" + new URLSearchParams({ previewId: startingPreviewID }) : ""),
      command,
      { signal },
    ),
  editComparisons: (command: EditReleaseWorkflowComparisonsRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("EditReleaseWorkflowComparisons", command, { signal }),
  discoverComparisonSource: (
    command: DiscoverReleaseWorkflowComparisonSourceRequest,
    signal?: AbortSignal,
  ) =>
    requestApp<ComparisonSourceDiscovery>("DiscoverReleaseWorkflowComparisonSource", command, {
      signal,
    }),
  stageMedia: (workflowID: string, expectedRevision: number, file: File, signal?: AbortSignal) => {
    const body = new FormData();
    body.set("workflowId", workflowID);
    body.set("expectedRevision", String(expectedRevision));
    body.set("file", file, file.name);
    return requestAppForm<WorkflowResourceRef>("StageReleaseWorkflowMedia", body, { signal });
  },
  attachMedia: (command: AttachReleaseWorkflowMediaRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("AttachReleaseWorkflowMedia", command, { signal }),
  uploadImages: (command: UploadReleaseWorkflowImagesRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("UploadReleaseWorkflowImages", command, { signal }),
  retryImageHost: (command: RetryReleaseWorkflowImageHostRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("RetryReleaseWorkflowImageHost", command, { signal }),
  removeHostedImages: (command: RemoveReleaseWorkflowHostedImagesRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("RemoveReleaseWorkflowHostedImages", command, { signal }),
  mediaURL: (workflowID: string, mediaID: string, mediaRevision: number, artifactID: string) => {
    const query = new URLSearchParams({
      workflowId: workflowID,
      mediaId: mediaID,
      mediaRevision: String(mediaRevision),
      artifactId: artifactID,
    });
    return withBasePath(`/api/app/release-workflow-media?${query.toString()}`);
  },
  saveDescriptionOverride: (
    command: SaveReleaseWorkflowDescriptionOverrideRequest,
    signal?: AbortSignal,
  ) =>
    requestApp<ReleaseWorkflowCurrent>("SaveReleaseWorkflowDescriptionOverride", command, {
      signal,
    }),
  resetDescriptionOverride: (
    command: ResetReleaseWorkflowDescriptionOverrideRequest,
    signal?: AbortSignal,
  ) =>
    requestApp<ReleaseWorkflowCurrent>("ResetReleaseWorkflowDescriptionOverride", command, {
      signal,
    }),
  retryFailedUploads: (command: RetryReleaseWorkflowUploadRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("RetryReleaseWorkflowUpload", command, { signal }),
  retryClientInjections: (
    command: RetryReleaseWorkflowClientInjectionRequest,
    signal?: AbortSignal,
  ) =>
    requestApp<ReleaseWorkflowCurrent>("RetryReleaseWorkflowClientInjection", command, { signal }),
  cancel: (command: CancelReleaseWorkflowRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("CancelReleaseWorkflow", command, { signal }),
  invalidateTrackers: (command: InvalidateReleaseWorkflowTrackersRequest, signal?: AbortSignal) =>
    requestApp<ReleaseWorkflowCurrent>("InvalidateReleaseWorkflowTrackers", command, { signal }),
  operation: (workflowID: string, operationID: string, signal?: AbortSignal) =>
    requestApp<Operation>(
      "GetReleaseWorkflowOperation",
      { workflowId: workflowID, operationId: operationID },
      { signal },
    ),
  cancelOperation: (workflowID: string, operationID: string, signal?: AbortSignal) =>
    requestApp<Operation>(
      "CancelReleaseWorkflowOperation",
      { workflowId: workflowID, operationId: operationID },
      { signal },
    ),
};

/** Owner-scoped controller for the database's single active input. */
export const activeInputClient = {
  cancelOpen: (request: CancelActiveInputOpenRequest, signal?: AbortSignal) =>
    requestApp<ActiveInputSnapshot>("CancelActiveInputOpen", request, { signal }),
  get: (signal?: AbortSignal) => requestAppGet<ActiveInputSnapshot>("GetActiveInput", { signal }),
  open: (request: OpenActiveInputRequest, signal?: AbortSignal) =>
    requestApp<ActiveInputSnapshot>("OpenActiveInput", request, { signal }),
  release: (request: ReleaseActiveInputRequest, signal?: AbortSignal) =>
    requestApp<ActiveInputSnapshot>("ReleaseActiveInput", request, { signal }),
  recover: (request: RecoverLegacyActiveInputRequest, signal?: AbortSignal) =>
    requestApp<ActiveInputSnapshot>("RecoverLegacyActiveInput", request, { signal }),
  reconcile: (request: ReconcileActiveInputRequest, signal?: AbortSignal) =>
    requestApp<ActiveInputSnapshot>("ReconcileActiveInput", request, { signal }),
};

/** Stateless generic BBCode rendering. */
export const descriptionClient = {
  render: (raw: string, previews: Readonly<Record<string, string>>, signal?: AbortSignal) =>
    requestApp<string>("RenderDescription", { Raw: raw, ImagePreviews: previews }, { signal }),
};

/** Config persistence plus browser-native import and download behavior. */
export const configClient = {
  /** Tests an encrypted draft without saving or activating it. */
  testConnection: (payload: string, target: ConnectionTestTarget, signal?: AbortSignal) =>
    requestApp<ConnectionTestResult>("TestConnection", { payload, target }, { signal }),
  get: (signal?: AbortSignal) => requestApp<string>("GetConfig", undefined, { signal }),
  getDefault: () => requestApp<string>("GetDefaultConfig"),
  /** Reads activation status without exposing the pending configuration. */
  getActivation: () => requestApp<ConfigActivation>("GetConfigActivation"),
  /** Saves a candidate and returns its activation status, which may still be pending. */
  save: (payload: string) => requestApp<ConfigActivation>("SaveConfig", { Payload: payload }),
  exportDownload: async () => {
    const payload = await requestApp<string>("ExportConfig");
    const blob = new Blob([payload], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = "upbrr-config.json";
    anchor.click();
    URL.revokeObjectURL(url);
    return anchor.download;
  },
  importFile: async (): Promise<ConfigImportResult> => {
    const fileData = await selectTextFile(".py,.yaml,.yml,.json");
    if (!fileData.name) return { message: "", warnings: [] };
    const response = await requestApp<{ result: string; warnings: string[] }>("ImportConfig", {
      FileName: fileData.name,
      FileContent: fileData.content,
    });
    return { message: response.result, warnings: response.warnings ?? [] };
  },
};

/** Sanitized recent-log and live-log stream operations. */
export const loggingClient = {
  getPath: () => requestApp<string>("GetLogPath"),
  getRecent: (limit: number) => requestApp<LogEntry[]>("GetRecentLogs", { Limit: limit }),
  startStream: () => requestApp<string>("StartLogStream"),
  stopStream: (streamID: string) => requestApp<void>("StopLogStream", { StreamID: streamID }),
  getExclusions: () => requestApp<string[]>("GetLogExclusions"),
  updateExclusions: (patterns: string[]) =>
    requestApp<void>("UpdateLogExclusions", { Patterns: patterns }),
};

/** Tracker-owned movable groups and field bindings for the defaults panel. */
export type DescriptionLayoutItem = Readonly<{
  id: string;
  label: string;
  fields?: string[];
  canHide?: boolean;
  canCompact?: boolean;
  visibilityNote?: string;
  labels?: { key: string; label: string; default: string }[];
}>;
export type DescriptionDefaultsTracker = Readonly<{ name: string; items: DescriptionLayoutItem[] }>;

/** Sample-only rendering; saving defaults uses the normal settings draft. */
export const descriptionDefaultsClient = {
  list: (signal?: AbortSignal) =>
    requestAppGet<DescriptionDefaultsTracker[]>("ListDescriptionDefaultsTrackers", { signal }),
  preview: (tracker: string, sample: string, draft: ConfigMap, signal?: AbortSignal) =>
    requestApp<string>(
      "PreviewDescriptionDefaults",
      { Tracker: tracker, Sample: sample, Draft: draft },
      { signal },
    ),
};

/** Tracker catalog and image-host policy metadata. */
export const trackerCatalogClient = {
  list: (signal?: AbortSignal) =>
    requestApp<TrackerCatalog>("ListTrackerCatalog", undefined, { signal }),
  getImageHostPolicyMetadata: (signal?: AbortSignal) =>
    requestApp<ImageHostPolicyMetadata>("GetImageHostPolicyMetadata", undefined, { signal }),
  getIcon: (domain: string, url: string) =>
    requestApp<string>("GetTrackerIcon", { Domain: domain, URL: url }),
};

/** Tracker authentication status, browser file import, login, 2FA, and removal. */
export const trackerAuthClient = {
  listCapabilities: () => requestApp<TrackerAuthCapability[]>("ListTrackerAuthCapabilities"),
  getStatus: (tracker: string) =>
    requestApp<TrackerAuthStatus>("GetTrackerAuthStatus", { Tracker: tracker }),
  importCookies: async (tracker: string) => {
    const input = document.createElement("input");
    input.type = "file";
    input.accept = ".txt,.json";
    const fileData = await new Promise<{ name: string; content: string }>((resolve, reject) => {
      input.onchange = () => {
        const file = input.files?.[0];
        if (!file) {
          resolve({ name: "", content: "" });
          return;
        }
        if (file.size > maxCookieImportContentBytes) {
          reject(
            new Error(
              `tracker auth: cookie file content exceeds ${maxCookieImportContentBytes} byte limit`,
            ),
          );
          return;
        }
        const reader = new FileReader();
        reader.onload = () => {
          const content = reader.result as string;
          if (encodedTextByteLength(content) > maxCookieImportContentBytes) {
            reject(
              new Error(
                `tracker auth: cookie file content exceeds ${maxCookieImportContentBytes} byte limit`,
              ),
            );
            return;
          }
          resolve({ name: file.name, content });
        };
        reader.onerror = () => reject(reader.error);
        reader.readAsText(file);
      };
      input.addEventListener("cancel", () => resolve({ name: "", content: "" }));
      input.click();
    });
    if (!fileData.name) return trackerAuthClient.getStatus(tracker);
    return trackerAuthClient.importCookieContent(tracker, fileData.name, fileData.content);
  },
  importCookieContent: (tracker: string, fileName: string, content: string) =>
    requestApp<TrackerAuthStatus>("ImportTrackerAuthCookieContent", {
      Tracker: tracker,
      FileName: fileName,
      Content: content,
    }),
  test: (tracker: string) => requestApp<TrackerAuthStatus>("TestTrackerAuth", { Tracker: tracker }),
  login: (tracker: string, login: TrackerAuthLoginRequest) =>
    requestApp<TrackerAuthStatus>("LoginTrackerAuth", { Tracker: tracker, Login: login }),
  submit2FA: (challengeID: string, code: string) =>
    requestApp<TrackerAuthStatus>("SubmitTrackerAuth2FA", { ChallengeID: challengeID, Code: code }),
  remove: (tracker: string) =>
    requestApp<TrackerAuthStatus>("DeleteTrackerAuth", { Tracker: tracker }),
};

type InputLogDetails = {
  DownloadID: string;
  Text: string;
  Coverage: "complete" | "partial" | "memory" | "expired";
};

type InputHistoryList = {
  Entries: HistoryEntry[];
  HistoryUnavailable?: boolean;
  LogsUnavailable?: boolean;
};

/** Persisted release history operations. */
export const historyClient = {
  log: (sourcePath: string, signal?: AbortSignal) =>
    requestApp<InputLogDetails>("GetInputLog", { SourcePath: sourcePath }, { signal }),
  logDownload: (id: string) => withBasePath(`/api/app/InputLog/${encodeURIComponent(id)}`),
  list: (signal?: AbortSignal) => requestAppGet<InputHistoryList>("ListInputHistory", { signal }),
  getOverview: (sourcePath: string, signal?: AbortSignal) =>
    requestApp<HistoryOverview>("GetHistoryOverview", { SourcePath: sourcePath }, { signal }),
  removeRelease: (sourcePath: string) =>
    requestApp<void>("DeleteHistoryRelease", { SourcePath: sourcePath }),
  removeLogs: (sourcePath: string) =>
    requestApp<void>("DeleteInputLogs", { SourcePath: sourcePath }),
};
