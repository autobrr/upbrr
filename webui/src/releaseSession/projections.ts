// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import type { BlurayReleaseCandidate, MetadataPreview, PrepareInput } from "../types";
import type {
  DescriptionInstructions,
  Operation as WorkflowOperationStatus,
  ReleaseFactInstructions,
  ReleaseCorrectionPatch,
  ReleaseWorkflowCurrent,
  TrackerReleaseProjection,
  PrepareInput as WorkflowPrepareInput,
  WorkflowIntent,
} from "../api/generated/release-workflow";
import type { PreparationIntent } from "./types";
import { correctionValuesFor } from "./reducer";

export type PendingInputUpdate = Readonly<{
  inputEditRevision: number;
  correctionDirty: boolean;
  resetFields: NonNullable<ReleaseCorrectionPatch["resetFields"]>;
  confirmFields: NonNullable<ReleaseCorrectionPatch["confirmFields"]>;
  valueFields: NonNullable<ReleaseCorrectionPatch["resetFields"]>;
  trackerInputAnswers: NonNullable<WorkflowIntent["trackerInputAnswers"]>;
  selectedTrackers: readonly string[];
}>;

/** Separates pure tracker questions from exact late-only preparation requirements. */
export const workflowQuestionnaires = (
  current: ReleaseWorkflowCurrent | null | undefined,
): (Pick<
  TrackerReleaseProjection,
  "trackerId" | "displayName" | "questionnaire" | "questionnaireAnswers"
> & { preparationQuestionnaire: TrackerReleaseProjection["questionnaire"] })[] => {
  const projections = current?.projections;
  if (!projections) return [];
  const dryRun = current.dryRun;
  const reports =
    dryRun?.workflowId === current.workflow.id &&
    dryRun.projectionSet.id === projections.id &&
    dryRun.projectionSet.revision === projections.revision
      ? dryRun.reports
      : [];
  const duplicateResults =
    current.dupes?.workflowId === current.workflow.id &&
    current.dupes.projectionSet.id === projections.id &&
    current.dupes.projectionSet.revision === projections.revision
      ? current.dupes.results
      : [];
  return projections.projections.map((projection) => {
    const fields = new Map((projection.questionnaire || []).map((field) => [field.key, field]));
    for (const field of duplicateResults.find((result) => result.trackerId === projection.trackerId)
      ?.questionnaire || []) {
      fields.set(field.key, field);
    }
    const preparationQuestionnaire: NonNullable<
      TrackerReleaseProjection["questionnaire"]
    >[number][] = [];
    for (const field of reports.find((report) => report.trackerId === projection.trackerId)
      ?.questionnaire || []) {
      // An empty required value rejects prior input. Display-only report values never become answers.
      const rejectedOrMissing = field.required && !(field.value ?? "").trim();
      const reviewed = fields.get(field.key);
      const updated = {
        ...field,
        value: rejectedOrMissing
          ? field.value
          : (reviewed?.value ?? projection.questionnaireAnswers?.[field.key] ?? field.value),
      };
      if (reviewed) fields.set(field.key, updated);
      else preparationQuestionnaire.push(updated);
    }
    return {
      trackerId: projection.trackerId,
      displayName: projection.displayName,
      questionnaire: [...fields.values()],
      preparationQuestionnaire,
      questionnaireAnswers: projection.questionnaireAnswers,
    };
  });
};

export const workflowViewValue = <T>(value: unknown): T => structuredClone(value) as T;

export const normalizedNames = (values: readonly string[]) =>
  Array.from(new Set(values.map((value) => value.trim().toUpperCase()).filter(Boolean)));

export const playlistSelectionComplete = (
  candidates: readonly { id: string; discId: string }[],
  selected: readonly string[],
) => {
  const selectedIDs = new Set(selected);
  const selectedDiscs = new Set(
    candidates
      .filter((candidate) => selectedIDs.has(candidate.id))
      .map((candidate) => candidate.discId.trim() || "single-disc"),
  );
  return (
    candidates.length > 0 &&
    new Set(candidates.map((candidate) => candidate.discId.trim() || "single-disc")).size ===
      selectedDiscs.size
  );
};

export const workflowFactInstructions = (
  instructions: PrepareInput["Instructions"],
): ReleaseFactInstructions => ({
  Identity: instructions.Identity,
  ...(instructions.Category !== undefined ? { Category: instructions.Category } : {}),
  ReleaseName: instructions.ReleaseName,
  Metadata: instructions.Metadata ?? {},
  SourceLookup: instructions.SourceLookup,
  Bluray: instructions.Bluray ?? null,
  Playlist: instructions.Playlist,
  TrackerIDs: instructions.TrackerIDs ?? {},
});

export const workflowPrepareInput = (input: PrepareInput): WorkflowPrepareInput => ({
  SourcePath: input.SourcePath,
  Intent: input.Intent,
  ExternalFreshness: "",
  Instructions: workflowFactInstructions(input.Instructions),
  Policy: {
    KeepFolder: input.Policy.KeepFolder,
    ...(input.Policy.IncludeSRT ? { IncludeSRT: true } : {}),
    KeepImages: input.Policy.KeepImages ?? false,
    OnlyID: input.Policy.OnlyID,
  },
  Search: {
    Skip: input.Search?.Skip ?? false,
    ...(input.Search?.Client !== undefined ? { Client: input.Search.Client } : {}),
  },
  Controls: {
    Interaction: input.Controls?.Interaction ?? "",
    CaptureHDRMetadata: input.Controls?.CaptureHDRMetadata ?? false,
    ...(input.Controls?.BlurayDetails ? { BlurayDetails: input.Controls.BlurayDetails } : {}),
    ConfirmBDMVRescan: input.Controls?.ConfirmBDMVRescan ?? false,
    ...(input.Controls?.ForceRecheck !== undefined
      ? { ForceRecheck: input.Controls.ForceRecheck }
      : {}),
  },
  Force: input.Force,
  RequirePrepared: false,
});

export const workflowDescriptionScreenshotLimit = (current: ReleaseWorkflowCurrent) => {
  // Let the exact media set supplied by the server determine the gallery when
  // the user also selected the main comparison column as release screenshots.
  if (current.media?.comparisons?.reuseMainScreenshots) return 0;
  return (
    current.media?.artifacts.filter(
      (artifact) => artifact.selected && artifact.kind === "screenshot",
    ).length || 0
  );
};

export const workflowDescriptionImageHostOverrides = (
  failedHosts: readonly string[],
): DescriptionInstructions["imageHost"] => {
  const FailedHosts = Array.from(
    new Set(failedHosts.map((host) => host.trim().toLowerCase()).filter(Boolean)),
  );
  return { FailedHosts, SkipUpload: true };
};

export const sameNames = (left: readonly string[], right: readonly string[]) => {
  const normalizedLeft = normalizedNames(left);
  const normalizedRight = normalizedNames(right);
  return (
    normalizedLeft.length === normalizedRight.length &&
    normalizedLeft.every((value) => normalizedRight.includes(value))
  );
};

export const isActiveWorkflowOperation = (
  operation: WorkflowOperationStatus | null | undefined,
): operation is WorkflowOperationStatus =>
  operation?.status === "queued" || operation?.status === "running";

export const isFailedWorkflowOperation = (operation: WorkflowOperationStatus) =>
  ["failed", "interrupted", "canceled"].includes(operation.status);

export const cloneIntent = (intent: PreparationIntent): PreparationIntent => ({
  sourceLookupURL: intent.sourceLookupURL,
  bluray: intent.bluray ? { ...intent.bluray } : null,
  identity: { ...intent.identity },
  metadata: {
    ...intent.metadata,
    ...(intent.metadata.Genres ? { Genres: [...intent.metadata.Genres] } : {}),
    ...(intent.metadata.AudioLanguages
      ? { AudioLanguages: [...intent.metadata.AudioLanguages] }
      : {}),
    ...(intent.metadata.SubtitleLanguages
      ? { SubtitleLanguages: [...intent.metadata.SubtitleLanguages] }
      : {}),
    ...(intent.metadata.HardcodedSubtitleLanguages
      ? { HardcodedSubtitleLanguages: [...intent.metadata.HardcodedSubtitleLanguages] }
      : {}),
    ...(intent.metadata.TrackAudioOrigins
      ? {
          TrackAudioOrigins: intent.metadata.TrackAudioOrigins.map((correction) => ({
            ...correction,
          })),
        }
      : {}),
    ...(intent.metadata.TrackLanguages
      ? {
          TrackLanguages: intent.metadata.TrackLanguages.map((correction) => ({
            ...correction,
            languages: [...correction.languages],
          })),
        }
      : {}),
  },
  releaseName: { ...intent.releaseName },
  playlist: {
    Set: intent.playlist.Set,
    Selected: [...intent.playlist.Selected],
    UseAll: intent.playlist.UseAll,
  },
  trackerSourceIDs: { ...intent.trackerSourceIDs },
  policy: { ...intent.policy },
  search: { ...intent.search },
});

export const emptyPreparationIntent = (): PreparationIntent => ({
  sourceLookupURL: "",
  identity: {},
  metadata: {},
  releaseName: {},
  playlist: { Set: false, Selected: [], UseAll: false },
  trackerSourceIDs: {},
  policy: { keepFolder: false, keepImages: false, onlyID: false },
  search: { skip: false, client: "" },
});

export const preparationWithoutFactCorrections = (
  input: WorkflowPrepareInput,
): WorkflowPrepareInput => ({
  ...input,
  Instructions: {
    ...input.Instructions,
    Identity: {},
    ReleaseName: {},
    Metadata: {},
    ...(input.Instructions.Category !== undefined ? { Category: undefined } : {}),
  },
});

export const correctionPatchFor = (
  current: ReleaseWorkflowCurrent,
  intent: PreparationIntent,
  update: PendingInputUpdate,
): ReleaseCorrectionPatch => ({
  values: correctionValuesFor(intent, update.valueFields),
  resetFields: update.resetFields.map((field) => ({ ...field })),
  confirmFields: update.confirmFields.map((field) => ({ ...field })),
  expectedRevision:
    current.corrections?.revision ?? current.factInstructions?.correctionRevision ?? 0,
});

// The API serializes automatic corrections as null; local drafts omit those keys.
const manualCorrections = <T extends object>(values: T): T => {
  const corrections = { ...values };
  for (const key in corrections) {
    if (corrections[key] === null || corrections[key] === undefined) delete corrections[key];
  }
  return corrections;
};

export const workflowPreparationIntent = (
  current: ReleaseWorkflowCurrent,
  submitted?: PreparationIntent,
): PreparationIntent => {
  const instructions = current.factInstructions?.instructions;
  const corrections = current.corrections?.corrections;
  return {
    sourceLookupURL: instructions?.SourceLookup || "",
    bluray: instructions?.Bluray ?? null,
    identity: manualCorrections(corrections?.identity || instructions?.Identity || {}),
    metadata: manualCorrections(corrections?.metadata || instructions?.Metadata || {}),
    releaseName: manualCorrections(corrections?.releaseName || instructions?.ReleaseName || {}),
    playlist: {
      Set: Boolean(instructions?.Playlist?.Set),
      Selected: [...(instructions?.Playlist?.Selected || [])],
      UseAll: Boolean(instructions?.Playlist?.UseAll),
    },
    trackerSourceIDs: { ...(instructions?.TrackerIDs || {}) },
    policy: submitted
      ? { ...submitted.policy }
      : { keepFolder: false, keepImages: false, onlyID: false },
    search: submitted ? { ...submitted.search } : { skip: false, client: "" },
  };
};

export const preparationWithEffectiveCorrections = (
  preparation: WorkflowPrepareInput,
  facts: ReleaseFactInstructions,
): WorkflowPrepareInput => ({
  ...preparation,
  Instructions: {
    ...preparation.Instructions,
    Identity: facts.Identity,
    ReleaseName: facts.ReleaseName,
    Metadata: facts.Metadata,
    ...(facts.Category !== undefined ? { Category: facts.Category } : { Category: undefined }),
  },
});

export const workflowSelectedInputTrackers = (current: ReleaseWorkflowCurrent) =>
  current.inputReadiness?.selectedTrackerIds ??
  current.selection?.trackerIds ??
  current.inputReview?.selectedTrackerIds;

export const metadataPreviewFromWorkflow = (
  current: ReleaseWorkflowCurrent,
): MetadataPreview | null => {
  const snapshot = current.release;
  if (!snapshot) return null;
  const release = snapshot.release;
  const trackerData = [...(snapshot.display.TrackerData || [])];
  return {
    SourcePath: release.Source.SourcePath,
    TrackerName: trackerData[0]?.Tracker || "",
    ReleaseName: snapshot.display.ReleaseName || release.Naming.ReleaseName,
    ReleaseNameOverrides: { ...(current.factInstructions?.instructions.ReleaseName || {}) },
    Release: {
      SourcePath: release.Source.SourcePath,
      Generation: release.Generation,
    },
    Identity: release.Identity,
    Display: workflowViewValue<MetadataPreview["Display"]>(snapshot.display),
    Bluray: workflowViewValue<MetadataPreview["Bluray"]>(release.ProviderMetadata.Bluray || null),
    Diagnostics: workflowViewValue<MetadataPreview["Diagnostics"]>(snapshot.diagnostics || []),
    TrackerData: workflowViewValue<MetadataPreview["TrackerData"]>(trackerData),
  };
};

export const preparationInputForWorkflow = (
  sourcePath: string,
  intent: PreparationIntent,
  confirmBDMVRescan: boolean,
  captureHDRMetadata = false,
): PrepareInput => ({
  SourcePath: sourcePath,
  Intent: "preview",
  Instructions: {
    Identity: { ...intent.identity },
    Category: intent.releaseName.Category,
    ReleaseName: { ...intent.releaseName },
    Metadata: { ...intent.metadata },
    SourceLookup: intent.sourceLookupURL.trim(),
    Bluray: intent.bluray ?? null,
    Playlist: {
      Set: intent.playlist.Set,
      Selected: [...intent.playlist.Selected],
      UseAll: intent.playlist.UseAll,
    },
    TrackerIDs: Object.fromEntries(
      Object.entries(intent.trackerSourceIDs).filter(([, value]) => value !== ""),
    ),
  },
  Policy: {
    KeepFolder: intent.policy.keepFolder,
    ...(intent.policy.keepFolder && intent.policy.includeSRT ? { IncludeSRT: true } : {}),
    KeepImages: intent.policy.keepImages,
    OnlyID: intent.policy.onlyID,
  },
  Search: {
    Skip: intent.search.skip,
    ...(intent.search.client.trim() ? { Client: intent.search.client.trim() } : {}),
  },
  Controls: {
    Interaction: "interactive",
    CaptureHDRMetadata: captureHDRMetadata,
    ConfirmBDMVRescan: confirmBDMVRescan,
  },
  Force: false,
});

export const preparationIntentFromInput = (input: PrepareInput): PreparationIntent => ({
  sourceLookupURL: input.Instructions.SourceLookup,
  bluray: input.Instructions.Bluray ?? null,
  identity: { ...input.Instructions.Identity },
  metadata: { ...(input.Instructions.Metadata || {}) },
  releaseName: { ...input.Instructions.ReleaseName },
  playlist: {
    Set: Boolean(input.Instructions.Playlist?.Set),
    Selected: [...(input.Instructions.Playlist?.Selected || [])],
    UseAll: Boolean(input.Instructions.Playlist?.UseAll),
  },
  trackerSourceIDs: { ...(input.Instructions.TrackerIDs || {}) },
  policy: {
    keepFolder: input.Policy.KeepFolder,
    ...(input.Policy.IncludeSRT ? { includeSRT: true } : {}),
    keepImages: input.Policy.KeepImages ?? false,
    onlyID: input.Policy.OnlyID,
  },
  search: {
    skip: input.Search?.Skip ?? false,
    client: input.Search?.Client || "",
  },
});

/** Projects requested detail results onto matching cards without publishing selection or release authority. */
export const metadataPreviewWithBlurayDetails = (
  preview: MetadataPreview | null,
  current: ReleaseWorkflowCurrent | null,
): MetadataPreview | null => {
  const operation = current?.operation;
  if (
    !preview?.Bluray ||
    !current?.release ||
    current.release.release.Source.SourcePath !== preview.SourcePath ||
    operation?.workflowId !== current.workflow.id ||
    operation.operation !== "preparation"
  )
    return preview;
  const details = new Map(
    (operation.items || [])
      .filter((item) => item.kind === "bluray_detail" && item.blurayCandidate)
      .map((item) => [item.blurayCandidate!.ReleaseID, item.blurayCandidate!]),
  );
  if (!details.size) return preview;
  const candidates = preview.Bluray.Candidates.map((candidate) => {
    const detail = details.get(candidate.ReleaseID);
    return detail
      ? {
          ...candidate,
          ...workflowViewValue<BlurayReleaseCandidate>(detail),
          Accepted: candidate.Accepted,
        }
      : candidate;
  });
  return {
    ...preview,
    Bluray: {
      ...preview.Bluray,
      Candidates: candidates,
      BestScore: Math.max(
        0,
        ...candidates.filter((c) => c.DetailsStatus === "complete").map((c) => c.Score),
      ),
    },
  };
};
