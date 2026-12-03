// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { isBluraySiteURL } from "../utils/providerId";

import type { ReactNode } from "react";
import { createContext, useContext, useEffect, useMemo, useReducer, useRef, useState } from "react";
import type {
  ApplicationInfo,
  OperationFailure,
  PrepareInput,
  ReleaseRef,
  ScreenshotPlan,
  ScreenshotPurpose,
  ScreenshotSelection,
  UploadImageHostFailure,
} from "../types";
import type {
  ActiveInputSnapshot,
  BlurayDetailRequest,
  BluraySelection,
  HDRAnalysisInstructions,
  AudioAnalysisInstructions,
  DescriptionInstructions,
  ContinueReleaseWorkflowRequest,
  DupeDecision,
  MediaCaptureInstructions,
  Operation as WorkflowOperationStatus,
  RequiredAction,
  ReleaseWorkflowCurrent,
  MediaTrackFacts,
  WorkflowGoal,
  WorkflowIntent,
  ComparisonInstructions,
  ComparisonSource,
  ComparisonPlan,
  FramePreview,
  WorkflowResourceRef,
} from "../api/generated/release-workflow";
import type { ReleaseSessionPorts } from "./ports";
import { productionReleaseSessionPorts } from "./production";
import { useProviderSearch } from "./providerSearch";
import {
  hasDifferentSourceDraft,
  initialSessionState,
  pendingCorrectionReview,
  sameScreenshotPlanAuthority,
  sessionReducer,
  type SessionState,
} from "./reducer";
import { canExecuteUpload, canRetrySubmission, canRetryClientInjection } from "./uploadEligibility";
import { routeAccess, type TrackerWorkflowRequirements } from "./navigation";
import {
  cloneIntent,
  correctionPatchFor,
  emptyPreparationIntent,
  isActiveWorkflowOperation,
  isFailedWorkflowOperation,
  metadataPreviewFromWorkflow,
  metadataPreviewWithBlurayDetails,
  normalizedNames,
  playlistSelectionComplete,
  preparationInputForWorkflow,
  preparationIntentFromInput,
  preparationWithEffectiveCorrections,
  preparationWithoutFactCorrections,
  sameNames,
  workflowDescriptionImageHostOverrides,
  workflowDescriptionScreenshotLimit,
  workflowFactInstructions,
  workflowPreparationIntent,
  workflowPrepareInput,
  workflowSelectedInputTrackers,
  workflowViewValue,
  workflowQuestionnaires,
  type PendingInputUpdate,
} from "./projections";
import type {
  HDRAnalysisGenerateInput,
  AudioAnalysisGenerateInput,
  PreparationIntent,
  ReleaseRoute,
  ReleaseSession,
  RouteAccess,
  UploadRunOptions,
  ScreenshotAction,
} from "./types";

const SessionContext = createContext<ReleaseSession | null>(null);
const comparisonPreviewRendering = (
  source: ComparisonSource,
  plan: ComparisonPlan | null | undefined,
) => {
  const reference = plan?.sources.find((candidate) => candidate.id === plan.mainSourceId);
  const mixedResolution =
    new Set(
      plan?.sources
        .filter((candidate) => !candidate.imported)
        .map((candidate) => `${candidate.width}x${candidate.height}`),
    ).size > 1;
  return JSON.stringify([
    source.label,
    source.toneMap,
    plan?.mainSourceId || "",
    "main-canvas-v1",
    plan?.screenshotSizing || "fit",
    plan?.preferences.scanMode || "fast",
    plan?.preferences.selectionWindow,
    plan?.resizeLargerOnly || false,
    plan?.resizeSmaller || false,
    mixedResolution,
    reference?.fingerprint,
    reference?.width,
    reference?.height,
  ]);
};

type WorkflowFacet = "screenshots" | "menuImages" | "uploadedImages" | "descriptions";
type ControllerKey =
  | WorkflowFacet
  | "activeInput"
  | "preparation"
  | "workflow"
  | "candidateCancellation";
type WorkflowCommand = Readonly<{
  controller: AbortController;
  release: ReleaseRef;
  sessionRevision: number;
  revision: number;
}>;
type BackendCommandAuthority = Readonly<{
  commandID: string;
  operationID: string;
  operationSequence: number;
  workflowID: string;
  workflowRevision: number;
}>;
type WorkflowCommandFailureAuthority = Omit<BackendCommandAuthority, "commandID"> &
  Readonly<{ current: ReleaseWorkflowCurrent }>;
type WorkflowCommandCallbacks = Readonly<{
  onAbort?: (authority: BackendCommandAuthority) => void;
  onError?: (error: unknown, authority: BackendCommandAuthority) => void;
  onStart?: (authority: BackendCommandAuthority) => void;
  onSuccess?: (current: ReleaseWorkflowCurrent, authority: BackendCommandAuthority) => void;
}>;
type ActiveSlotAuthority = Readonly<{
  revision: number;
  inputID: string;
  sourceVersion: string;
  workflowID: string;
}>;

const errorText = (error: unknown) =>
  error instanceof Error && error.message ? error.message : String(error);

const selectedTrackerInputAnswers = (
  answers: PendingInputUpdate["trackerInputAnswers"],
  trackers: readonly string[],
) =>
  Object.fromEntries(
    Object.entries(answers).filter(
      ([tracker, fields]) => trackers.includes(tracker) && Object.keys(fields).length > 0,
    ),
  );

const operationFailureFromError = (error: unknown): OperationFailure | null => {
  if (!error || typeof error !== "object" || !("failure" in error)) return null;
  const failure = (error as { failure?: unknown }).failure;
  if (!failure || typeof failure !== "object") return null;
  const candidate = failure as Partial<OperationFailure>;
  if (
    typeof candidate.Code !== "string" ||
    typeof candidate.Operation !== "string" ||
    typeof candidate.Message !== "string" ||
    typeof candidate.Recovery !== "string"
  ) {
    return null;
  }
  return candidate as OperationFailure;
};

const workflowOperationFailureError = (failure: Readonly<{ Message: string; Recovery: string }>) =>
  Object.assign(
    new Error(
      failure.Recovery && failure.Recovery !== "none"
        ? `${failure.Message} Recovery: ${failure.Recovery.replaceAll("_", " ")}.`
        : failure.Message,
    ),
    { failure },
  );

const workflowCommandFailureAuthority = Symbol("workflowCommandFailureAuthority");

const withWorkflowCommandFailureAuthority = (
  error: Error,
  current: ReleaseWorkflowCurrent,
  operation: WorkflowOperationStatus,
) =>
  Object.assign(error, {
    [workflowCommandFailureAuthority]: {
      current,
      operationID: operation.id,
      operationSequence: operation.sequence,
      workflowID: current.workflow.id,
      workflowRevision: current.workflow.revision,
    } satisfies WorkflowCommandFailureAuthority,
  });

const commandFailureAuthorityFromError = (
  error: unknown,
): WorkflowCommandFailureAuthority | null => {
  if (!error || typeof error !== "object" || !(workflowCommandFailureAuthority in error)) {
    return null;
  }
  return (error as { [workflowCommandFailureAuthority]: WorkflowCommandFailureAuthority })[
    workflowCommandFailureAuthority
  ];
};

const waitForWorkflowPoll = (signal: AbortSignal, delay = 1000) =>
  new Promise<void>((resolve, reject) => {
    if (signal.aborted) {
      reject(signal.reason ?? new DOMException("Aborted", "AbortError"));
      return;
    }
    const timeout = window.setTimeout(() => {
      signal.removeEventListener("abort", onAbort);
      resolve();
    }, delay);
    const onAbort = () => {
      window.clearTimeout(timeout);
      reject(signal.reason ?? new DOMException("Aborted", "AbortError"));
    };
    signal.addEventListener("abort", onAbort, { once: true });
  });

const questionnaireSnapshotKey = (state: SessionState) =>
  JSON.stringify([
    state.activeInput.inputID,
    state.activeInput.sourceVersion,
    state.workflowView.current?.workflow.id,
    state.workflowView.current?.release?.id,
    state.workflowView.current?.release?.revision,
    state.inputEditRevision,
    state.selectedTrackers,
  ]);

const workflowStorageKey = "upbrr.activeReleaseWorkflow";
const cancellationStorageKey = "upbrr.cancellingReleaseOperation";

const storedCancellation = () => {
  try {
    const value: unknown = JSON.parse(
      window.sessionStorage.getItem(cancellationStorageKey) || "null",
    );
    if (
      value &&
      typeof value === "object" &&
      "workflowID" in value &&
      "operationID" in value &&
      typeof value.workflowID === "string" &&
      typeof value.operationID === "string"
    )
      return value;
  } catch {
    // Cancellation still works when session storage is unavailable.
  }
  return null;
};

const storeCancellation = (operation: { workflowID: string; operationID: string } | null) => {
  try {
    if (operation) window.sessionStorage.setItem(cancellationStorageKey, JSON.stringify(operation));
    else window.sessionStorage.removeItem(cancellationStorageKey);
  } catch {
    // Reload recovery is advisory; the backend remains authoritative.
  }
};

const timestampedCommandID = (prefix: string, revision?: number) =>
  `${prefix}-${Date.now().toString(36)}${revision === undefined ? "" : `-${revision.toString(36)}`}`;

const storeWorkflowID = (workflowID: string) => {
  try {
    if (workflowID) window.sessionStorage.setItem(workflowStorageKey, workflowID);
    else window.sessionStorage.removeItem(workflowStorageKey);
  } catch {
    // Storage can be unavailable in hardened/private browser contexts.
  }
};

/** Owns canonical release workflow state, cancellation, correlation, and transport ports. */
export function ReleaseSessionProvider({
  ports,
  defaultTrackers = [],
  testRuntime,
  runtimeInfoReady = true,
  children,
}: Readonly<{
  ports?: ReleaseSessionPorts;
  defaultTrackers?: readonly string[];
  testRuntime?: ApplicationInfo["testRuntime"];
  runtimeInfoReady?: boolean;
  children: ReactNode;
}>) {
  const [state, dispatch] = useReducer(sessionReducer, undefined, initialSessionState);
  const [hdrCommandFailure, setHDRCommandFailure] = useState<Readonly<{
    workflowID: string;
    workflowRevision: number;
    commandID: string;
    operationID: string;
    operationSequence: number;
    message: string;
  }> | null>(null);
  const [hdrCancellation, setHDRCancellation] = useState<Readonly<{
    workflowID: string;
    operationID: string;
    error: string;
  }> | null>(null);
  const [audioCommandFailure, setAudioCommandFailure] = useState<Readonly<{
    workflowID: string;
    workflowRevision: number;
    commandID: string;
    operationID: string;
    operationSequence: number;
    message: string;
  }> | null>(null);
  const [screenshotLocalAction, setScreenshotLocalAction] = useState<ScreenshotAction | null>(null);
  const [screenshotCommand, setScreenshotCommand] = useState<Readonly<{
    workflowID: string;
    workflowRevision: number;
    commandID: string;
    operationID: string;
    operationSequence: number;
    action: ScreenshotAction;
    status: "running" | "error";
    message: string;
  }> | null>(null);
  const [candidateOperation, setCandidateOperation] = useState<Readonly<{
    workflowID: string;
    operationID: string;
  }> | null>(null);
  const [comparisonPreviews, setComparisonPreviews] = useState<
    Readonly<
      Record<
        string,
        Readonly<{
          workflowID: string;
          fingerprint: string;
          rendering: string;
          preview: FramePreview;
          expired?: boolean;
        }>
      >
    >
  >({});
  useEffect(() => {
    const expiry = Math.min(
      ...Object.values(comparisonPreviews).flatMap(({ preview, expired }) => {
        const expires = Date.parse(preview.expiresAt);
        return !expired && preview.observedIdentity && Number.isFinite(expires) ? [expires] : [];
      }),
    );
    if (!Number.isFinite(expiry)) return;
    const timer = window.setTimeout(
      () => {
        const now = Date.now();
        setComparisonPreviews((previous) =>
          Object.fromEntries(
            Object.entries(previous).map(([id, retained]) => [
              id,
              retained.preview.observedIdentity && Date.parse(retained.preview.expiresAt) <= now
                ? { ...retained, expired: true }
                : retained,
            ]),
          ),
        );
      },
      Math.max(0, expiry - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [comparisonPreviews]);
  const [questionnaireRefresh, setQuestionnaireRefresh] = useState<Readonly<{
    key: string;
    status: "running" | "ready" | "error";
    error: string;
  }> | null>(null);
  const liveTest = testRuntime?.mode === "live_test";
  const mutationsAllowed = runtimeInfoReady && !liveTest;
  const uploadOptions = { ...state.uploadOptions, noSeed: liveTest || state.uploadOptions.noSeed };
  const normalizedDefaultTrackers = useMemo(
    () => normalizedNames(defaultTrackers),
    [defaultTrackers],
  );
  const questionnaireController = useRef<AbortController | null>(null);
  const controllers = useRef<Partial<Record<ControllerKey, AbortController>>>({});
  const [cancellationView, setCancellationView] = useState({
    pending: false,
    retry: false,
    message: "",
  });
  const dismissedWorkflowOperations = useRef(new WeakMap<AbortSignal, WorkflowOperationStatus>());
  const observedOperations = useRef(
    new WeakMap<
      AbortSignal,
      {
        slot: ActiveSlotAuthority;
        workflowID: string;
        operation: WorkflowOperationStatus;
      }
    >(),
  );
  const cancellation = useRef<{
    controller: AbortController;
    promise: Promise<boolean>;
    resolve: (confirmed: boolean) => void;
    operationID: string;
    requestFailed: boolean;
    opening: Promise<void> | null;
  } | null>(null);
  const openingRequest = useRef<{ controller: AbortController; commandID: string } | null>(null);
  const candidateAttempt = useRef<{
    controller: AbortController;
    sourcePath: string;
    commandRevision: number;
    correlationID: string;
    cancelRequested: boolean;
    cancellationTimeout: number | null;
    cancellationController: AbortController | null;
    cancellation: Promise<boolean> | null;
    settled: Promise<void>;
    operation: { workflowID: string; status: WorkflowOperationStatus } | null;
  } | null>(null);
  const stateRef = useRef(state);
  stateRef.current = state;
  const activeAuthority = useRef({
    state: "empty",
    revision: 0,
    inputID: "",
    sourceVersion: "",
    workflowID: "",
    workflowRevision: 0,
  });
  const preparationRevision = useRef(0);
  const lastPreparation = useRef<{
    operation: "prepare" | "reset";
    sourcePath: string;
    intent: PreparationIntent;
    captureHDRMetadata?: boolean;
  } | null>(null);
  const workflowRevisions = useRef<Partial<Record<WorkflowFacet, number>>>({});
  const lastWorkflowError = useRef<unknown>(null);
  const activePorts = useMemo(() => ports ?? productionReleaseSessionPorts(), [ports]);
  const providerSearchCategory = (
    state.preparationIntent.releaseName.Category ||
    state.preview?.Identity?.Category ||
    "UNKNOWN"
  ).toUpperCase();
  const providerSearch = useProviderSearch(
    activePorts.providerSearch,
    JSON.stringify([
      state.activeInput.inputID,
      state.activeInput.sourceVersion,
      state.selectedSource,
      state.sourceDraft,
      state.preview?.Release.Generation,
      providerSearchCategory,
      state.preparation.status === "running",
    ]),
    providerSearchCategory,
  );
  const workflowView = state.workflowView;
  const questionnaireKey = questionnaireSnapshotKey(state);

  const backendCommandAuthority = (
    commandID: string,
    current: ReleaseWorkflowCurrent,
  ): BackendCommandAuthority => ({
    commandID,
    operationID: current.operation?.id || "",
    operationSequence: current.operation?.sequence || 0,
    workflowID: current.workflow.id,
    workflowRevision: current.workflow.revision,
  });

  const commandFailureSuperseded = (
    failure: BackendCommandAuthority,
    current: ReleaseWorkflowCurrent,
  ) => {
    if (failure.workflowID !== current.workflow.id) return true;
    if (current.workflow.revision > failure.workflowRevision) return true;
    if (!failure.operationID) return false;
    if (current.operation?.id !== failure.operationID) return true;
    return current.operation.sequence > failure.operationSequence;
  };

  const applyActiveInputSnapshot = (
    snapshot: ActiveInputSnapshot,
    status: "running" | "ready",
    capturedInputEditRevision: number,
    preserveInputDraft = false,
    submittedIntent?: PreparationIntent,
    requestedSourcePath?: string,
    submittedTrackers?: readonly string[],
    trackerInputsAccepted = false,
  ) => {
    const latest = activeAuthority.current;
    const inputID = snapshot.inputId || "";
    const sourceVersion = snapshot.sourceVersion || "";
    const workflowID = snapshot.current?.workflow.id || "";
    const workflowRevision = snapshot.current?.workflow.revision || 0;
    const maskedPreviousProcess =
      snapshot.state === "recovering" &&
      !snapshot.current &&
      !snapshot.inputId &&
      !snapshot.sourceVersion;
    if (snapshot.revision < latest.revision) return false;
    if (
      snapshot.revision === latest.revision &&
      latest.state === "recovering" &&
      !latest.workflowID &&
      workflowID &&
      !stateRef.current.activeInput.recoveryWorkflowIDs.includes(workflowID)
    ) {
      return false;
    }
    if (
      snapshot.revision === latest.revision &&
      !maskedPreviousProcess &&
      latest.inputID &&
      (inputID !== latest.inputID || sourceVersion !== latest.sourceVersion)
    ) {
      return false;
    }
    if (
      snapshot.revision === latest.revision &&
      !maskedPreviousProcess &&
      latest.workflowID &&
      (workflowID !== latest.workflowID || workflowRevision < latest.workflowRevision)
    ) {
      return false;
    }
    activeAuthority.current = {
      state: snapshot.state,
      revision: snapshot.revision,
      inputID,
      sourceVersion,
      workflowID,
      workflowRevision,
    };
    if (workflowID) storeWorkflowID(workflowID);
    else storeWorkflowID("");
    const current = snapshot.current || null;
    dispatch({
      type: "active_input_applied",
      snapshot,
      status,
      preview: current ? metadataPreviewFromWorkflow(current) : null,
      intent: current ? workflowPreparationIntent(current, submittedIntent) : null,
      capturedInputEditRevision,
      selectedTrackers: current
        ? (workflowSelectedInputTrackers(current) ?? submittedTrackers)
        : submittedTrackers,
      ...(requestedSourcePath ? { requestedSourcePath } : {}),
      trackerInputsAccepted,
      preserveInputDraft,
    });
    return true;
  };

  const activeSnapshotWithCurrent = (current: ReleaseWorkflowCurrent): ActiveInputSnapshot => ({
    state: activeAuthority.current.state,
    revision: activeAuthority.current.revision,
    ...(activeAuthority.current.inputID ? { inputId: activeAuthority.current.inputID } : {}),
    ...(activeAuthority.current.sourceVersion
      ? { sourceVersion: activeAuthority.current.sourceVersion }
      : {}),
    current,
  });

  const activeSlotAuthority = (): ActiveSlotAuthority => ({
    revision: activeAuthority.current.revision,
    inputID: activeAuthority.current.inputID,
    sourceVersion: activeAuthority.current.sourceVersion,
    workflowID: activeAuthority.current.workflowID,
  });

  const activeSlotMatches = (expected: ActiveSlotAuthority) => {
    const current = activeAuthority.current;
    return (
      current.revision === expected.revision &&
      current.inputID === expected.inputID &&
      current.sourceVersion === expected.sourceVersion &&
      current.workflowID === expected.workflowID
    );
  };

  const hasOpaqueRecoveringInput = () =>
    activeAuthority.current.state === "recovering" &&
    !activeAuthority.current.workflowID &&
    stateRef.current.activeInput.recoveryWorkflowIDs.length === 0;

  useEffect(() => {
    dispatch({
      type: "default_trackers_received",
      sessionRevision: state.sessionRevision,
      trackers: normalizedDefaultTrackers,
    });
  }, [normalizedDefaultTrackers, state.sessionRevision]);

  const publishWorkflowCurrent = (current: ReleaseWorkflowCurrent, status: "running" | "ready") => {
    const authority = activeAuthority.current;
    if (
      authority.workflowID !== current.workflow.id ||
      current.workflow.revision < authority.workflowRevision
    ) {
      return current;
    }
    activeAuthority.current = {
      ...authority,
      workflowRevision: current.workflow.revision,
    };
    storeWorkflowID(current.workflow.id);
    const selectedTrackers = workflowSelectedInputTrackers(current);
    if (selectedTrackers) {
      dispatch({ type: "trackers_received", trackers: selectedTrackers });
    }
    setHDRCommandFailure((failure) =>
      failure && commandFailureSuperseded(failure, current) ? null : failure,
    );
    setHDRCancellation((feedback) =>
      feedback?.workflowID === current.workflow.id &&
      current.operation?.id === feedback.operationID &&
      isActiveWorkflowOperation(current.operation)
        ? feedback
        : null,
    );
    setAudioCommandFailure((failure) =>
      failure && commandFailureSuperseded(failure, current) ? null : failure,
    );
    setScreenshotCommand((command) =>
      command?.status === "error" && commandFailureSuperseded(command, current) ? null : command,
    );
    if (
      isActiveWorkflowOperation(current.operation) &&
      current.operation.id !== stateRef.current.workflowView.current?.operation?.id
    ) {
      resetCancellationFeedback();
    }
    dispatch({ type: "workflow_current_published", status, current });
    return current;
  };

  const acceptWorkflowCurrent = (current: ReleaseWorkflowCurrent) =>
    publishWorkflowCurrent(current, "ready");

  const finishCancellation = (signal: AbortSignal, confirmed: boolean, message: string) => {
    const request = cancellation.current;
    if (request?.controller.signal !== signal) return;
    cancellation.current = null;
    if (confirmed) storeCancellation(null);
    setCancellationView({ pending: false, retry: false, message });
    request.resolve(confirmed);
  };

  const resetCancellationFeedback = (
    controller?: AbortController,
    previousController?: AbortController,
  ) => {
    // An unconfirmed cancellation still belongs to its active operation.
    if (cancellation.current) return;
    // Async callers may hold an older render; retain the operation this attempt dismisses.
    const current = stateRef.current.workflowView.current?.operation;
    const operation =
      current?.status === "canceled"
        ? current
        : previousController && dismissedWorkflowOperations.current.get(previousController.signal);
    if (
      controller &&
      operation?.status === "canceled" &&
      !dismissedWorkflowOperations.current.has(controller.signal)
    ) {
      dismissedWorkflowOperations.current.set(controller.signal, operation);
    }
    setCancellationView({ pending: false, retry: false, message: "" });
    dispatch({ type: "workflow_attempt_started" });
  };

  const requestCancellation = (controller: AbortController) => {
    if (cancellation.current) return cancellation.current.promise;
    let resolve!: (confirmed: boolean) => void;
    const promise = new Promise<boolean>((complete) => {
      resolve = complete;
    });
    cancellation.current = {
      controller,
      promise,
      resolve,
      operationID: "",
      requestFailed: false,
      opening: null,
    };
    setCancellationView({ pending: true, retry: false, message: "" });
    const observed = observedOperations.current.get(controller.signal);
    if (
      observed &&
      activeSlotMatches(observed.slot) &&
      isActiveWorkflowOperation(observed.operation)
    ) {
      sendCancellation(observed.workflowID, observed.operation);
    } else if (openingRequest.current?.controller === controller) {
      cancelOpeningRequest();
    }
    return promise;
  };

  const cancelOpeningRequest = () => {
    const request = cancellation.current;
    const opening = openingRequest.current;
    if (!request || !opening || request.controller !== opening.controller) return;
    request.requestFailed = false;
    setCancellationView({ pending: true, retry: false, message: "" });
    request.opening = activePorts.activeInput
      .cancelOpen({ idempotencyKey: opening.commandID }, request.controller.signal)
      .then((snapshot) => {
        if (cancellation.current !== request || openingRequest.current !== opening) return;
        const preparation = stateRef.current.preparation;
        const active = isActiveWorkflowOperation(snapshot.current?.operation);
        applyActiveInputSnapshot(
          snapshot,
          active ? "running" : "ready",
          stateRef.current.inputEditRevision,
          true,
        );
        if (!active)
          dispatch({ type: "preparation_cancelled", correlationID: preparation.correlationID });
        finishCancellation(
          request.controller.signal,
          true,
          active
            ? "Source verification stopped. Another operation is active; review its progress before retrying."
            : "Work canceled. Selected input and retained results are available for review or retry.",
        );
        if (controllers.current.preparation === request.controller)
          delete controllers.current.preparation;
        if (controllers.current.workflow === request.controller)
          delete controllers.current.workflow;
        request.controller.abort();
      })
      .catch(() => {
        if (cancellation.current !== request || openingRequest.current !== opening) return;
        request.requestFailed = true;
        setCancellationView({
          pending: true,
          retry: true,
          message:
            "Cancellation request could not be confirmed. Progress remains live; retry cancellation.",
        });
      });
  };

  const sendCancellation = (workflowID: string, operation: WorkflowOperationStatus) => {
    const request = cancellation.current;
    if (!request || request.operationID === operation.id) return;
    const hdrTarget =
      operation.operation === "analyze_hdr" ? { workflowID, operationID: operation.id } : null;
    if (hdrTarget) {
      setHDRCommandFailure(null);
      setHDRCancellation(null);
    }
    request.operationID = operation.id;
    storeCancellation({ workflowID, operationID: operation.id });
    request.requestFailed = false;
    setCancellationView({ pending: true, retry: false, message: "" });
    // The request is advisory; progress and terminal confirmation keep polling independently.
    void activePorts.workflow
      .cancelOperation(workflowID, operation.id, request.controller.signal)
      .then((acknowledgement) => {
        if (
          cancellation.current !== request ||
          !hdrTarget ||
          acknowledgement.workflowId !== workflowID ||
          acknowledgement.id !== operation.id
        )
          return;
        setHDRCancellation(
          isActiveWorkflowOperation(acknowledgement) ? { ...hdrTarget, error: "" } : null,
        );
      })
      .catch((error: unknown) => {
        if (cancellation.current !== request) return;
        if (hdrTarget)
          setHDRCancellation({
            ...hdrTarget,
            error:
              operationFailureFromError(error)?.Message ||
              "HDR analysis could not be canceled. Retry the request.",
          });
        request.requestFailed = true;
        setCancellationView({
          pending: true,
          retry: true,
          message:
            "Cancellation request could not be confirmed. Progress remains live; retry cancellation.",
        });
      });
  };

  const releaseWorkflowController = (controller: AbortController) => {
    if (controllers.current.workflow === controller) delete controllers.current.workflow;
    finishCancellation(
      controller.signal,
      false,
      "Cancellation could not be confirmed. Work may still be running; reload to review it or retry Cancel.",
    );
  };

  const awaitWorkflowCommand = async (
    initial: ReleaseWorkflowCurrent,
    signal: AbortSignal,
    expectedSlot = activeSlotAuthority(),
  ): Promise<ReleaseWorkflowCurrent> => {
    const workflowID = initial.workflow.id;
    if (
      signal.aborted ||
      !activeSlotMatches(expectedSlot) ||
      expectedSlot.workflowID !== workflowID
    ) {
      throw new DOMException("Active input changed.", "AbortError");
    }
    dismissedWorkflowOperations.current.delete(signal);
    publishWorkflowCurrent(initial, "running");
    let operation = initial.operation;
    if (operation)
      observedOperations.current.set(signal, { slot: expectedSlot, workflowID, operation });
    const retainedCancellation = storedCancellation();
    if (
      !cancellation.current &&
      !candidateAttempt.current?.cancelRequested &&
      retainedCancellation?.workflowID === workflowID &&
      retainedCancellation.operationID === operation?.id
    ) {
      const controller = Object.values(controllers.current).find(
        (value) => value?.signal === signal,
      );
      if (controller) void requestCancellation(controller);
    }
    if (!isActiveWorkflowOperation(operation) && cancellation.current?.controller.signal !== signal)
      return initial;

    while (operation && isActiveWorkflowOperation(operation)) {
      const request = cancellation.current;
      if (request?.controller.signal === signal) {
        sendCancellation(workflowID, operation);

        if (signal.aborted || !activeSlotMatches(expectedSlot)) {
          throw new DOMException("Active input changed.", "AbortError");
        }
      }
      await waitForWorkflowPoll(signal);
      if (signal.aborted || !activeSlotMatches(expectedSlot)) {
        throw new DOMException("Active input changed.", "AbortError");
      }
      operation = await activePorts.workflow.operation(workflowID, operation.id, signal);
      if (signal.aborted || !activeSlotMatches(expectedSlot)) {
        throw new DOMException("Active input changed.", "AbortError");
      }
      const update = operation;
      dispatch({
        type: "workflow_operation_updated",
        workflowID: initial.workflow.id,
        operation: update,
      });
    }

    if (signal.aborted || !activeSlotMatches(expectedSlot)) {
      throw new DOMException("Active input changed.", "AbortError");
    }
    const current = await activePorts.workflow.current(workflowID, signal);
    if (signal.aborted || !activeSlotMatches(expectedSlot)) {
      throw new DOMException("Active input changed.", "AbortError");
    }
    publishWorkflowCurrent(current, "running");
    const terminalOperation = operation as WorkflowOperationStatus | undefined;
    if (
      cancellation.current?.controller.signal === signal ||
      terminalOperation?.status === "canceled"
    ) {
      const anotherOperationActive =
        current.operation?.id !== terminalOperation?.id &&
        isActiveWorkflowOperation(current.operation);
      applyActiveInputSnapshot(
        activeSnapshotWithCurrent(current),
        anotherOperationActive ? "running" : "ready",
        stateRef.current.inputEditRevision,
        true,
      );
      if (
        terminalOperation?.status === "canceled" &&
        (controllers.current.preparation?.signal === signal || !current.release) &&
        !anotherOperationActive &&
        stateRef.current.preparation.status === "running"
      ) {
        dispatch({
          type: "preparation_cancelled",
          correlationID: stateRef.current.preparation.correlationID,
        });
      }
      const failed =
        terminalOperation &&
        terminalOperation.status !== "canceled" &&
        isFailedWorkflowOperation(terminalOperation);
      if (failed && !anotherOperationActive) {
        const failure = terminalOperation.failures?.[0]?.failure;
        failBackendWorkflow(
          failure
            ? workflowOperationFailureError(failure)
            : new Error(
                terminalOperation.message || `Workflow operation ${terminalOperation.status}.`,
              ),
        );
      }
      const controller = Object.values(controllers.current).find(
        (value) => value?.signal === signal,
      );
      finishCancellation(
        signal,
        true,
        anotherOperationActive
          ? "The requested operation ended. Another operation is active; review its progress before retrying."
          : terminalOperation?.status === "canceled"
            ? "Work canceled. Selected input and retained results are available for review or retry."
            : failed
              ? "Work ended with an error. Review its failure and recovery actions before retrying."
              : "Work finished. Review retained results and any recovery actions before retrying.",
      );
      controller?.abort();
      throw new DOMException("Workflow continuation canceled.", "AbortError");
    }
    if (terminalOperation && isFailedWorkflowOperation(terminalOperation)) {
      const failure = terminalOperation.failures?.[0]?.failure;
      if (failure) {
        throw withWorkflowCommandFailureAuthority(
          workflowOperationFailureError(failure),
          current,
          terminalOperation,
        );
      }
      throw withWorkflowCommandFailureAuthority(
        new Error(terminalOperation.message || `Workflow operation ${terminalOperation.status}.`),
        current,
        terminalOperation,
      );
    }
    return current;
  };

  const awaitWorkflowOperationTerminal = async (
    workflowID: string,
    initial: WorkflowOperationStatus,
    signal: AbortSignal,
  ): Promise<WorkflowOperationStatus> => {
    let operation = initial;
    while (isActiveWorkflowOperation(operation)) {
      await waitForWorkflowPoll(signal);
      operation = await activePorts.workflow.operation(workflowID, operation.id, signal);
      dispatch({ type: "workflow_operation_updated", workflowID, operation });
    }
    return operation;
  };

  const cancelAcceptedCandidate = (
    attempt: NonNullable<typeof candidateAttempt.current>,
    workflowID: string,
    operation: WorkflowOperationStatus,
  ): Promise<boolean> => {
    if (cancellation.current?.controller === attempt.controller)
      return cancellation.current.promise;
    if (attempt.cancellation) return attempt.cancellation;
    attempt.cancelRequested = true;
    setCancellationView({ pending: true, retry: false, message: "" });
    storeCancellation({ workflowID, operationID: operation.id });
    attempt.cancellation = (async () => {
      abortController("candidateCancellation");
      const controller = new AbortController();
      controllers.current.candidateCancellation = controller;
      attempt.cancellationController = controller;
      const timeout =
        attempt.cancellationTimeout ?? window.setTimeout(() => controller.abort(), 30_000);
      let finished = false;
      try {
        const slot = activeSlotAuthority();
        let terminal = isActiveWorkflowOperation(operation)
          ? await activePorts.workflow.cancelOperation(workflowID, operation.id, controller.signal)
          : operation;
        while (isActiveWorkflowOperation(terminal)) {
          await waitForWorkflowPoll(controller.signal);
          terminal = await activePorts.workflow.operation(
            workflowID,
            operation.id,
            controller.signal,
          );
        }
        const retained = storedCancellation();
        if (retained?.workflowID === workflowID && retained.operationID === operation.id)
          storeCancellation(null);
        if (controller.signal.aborted) throw new Error("Inspection confirmation ended.");
        if ((terminal as WorkflowOperationStatus).status !== "canceled") {
          finished = true;
          throw new Error("Inspection did not cancel.");
        }
        attempt.controller.abort();
        if (
          activeSlotMatches(slot) &&
          stateRef.current.workflowView.current?.operation?.id === operation.id
        ) {
          dispatch({ type: "workflow_operation_updated", workflowID, operation: terminal });
        }
        dispatch({ type: "preparation_cancelled", correlationID: attempt.correlationID });
        return true;
      } catch {
        attempt.controller.abort();
        if (controllers.current.candidateCancellation !== controller) return false;
        dispatch({
          type: "preparation_failed",
          sourcePath: attempt.sourcePath,
          commandRevision: attempt.commandRevision,
          correlationID: attempt.correlationID,
          error: finished
            ? "Inspection finished before cancellation. Refresh the workflow to review its result."
            : "Could not confirm cancellation; inspection may still be running. Refresh the workflow before retrying.",
          failure: null,
        });
        return false;
      } finally {
        window.clearTimeout(timeout);
        if (controllers.current.candidateCancellation === controller)
          delete controllers.current.candidateCancellation;
      }
    })();
    void attempt.cancellation.then((confirmed) => {
      if (
        (cancellation.current && cancellation.current.controller !== attempt.controller) ||
        (candidateAttempt.current &&
          candidateAttempt.current !== attempt &&
          candidateAttempt.current.cancelRequested)
      )
        return;
      const current = stateRef.current.workflowView.current;
      const ownsView =
        current?.workflow.id === workflowID && current.operation?.id === operation.id;
      setCancellationView({
        pending: false,
        retry: false,
        message:
          confirmed && ownsView
            ? "Work canceled. Selected input and retained results are available for review or retry."
            : "Inspection cancellation could not be confirmed. Refresh the workflow to review its result before retrying.",
      });
    });
    return attempt.cancellation;
  };

  const restoreRejectedCancellation = (controller: AbortController) => {
    dispatch({
      type: "workflow_attempt_rejected",
      operation: dismissedWorkflowOperations.current.get(controller.signal),
    });
  };

  const failBackendWorkflow = (error: unknown, rejectedController?: AbortController) => {
    if (rejectedController) restoreRejectedCancellation(rejectedController);
    const failure = operationFailureFromError(error);
    if (failure?.Code === "missing_prerequisite" && failure.Recovery === "refresh_release") {
      storeWorkflowID("");
    }
    dispatch({
      type: "workflow_view_failed",
      error: failure?.Message || "Workflow request failed. Retry the request.",
      failure,
    });
    return null;
  };

  const continueBackendGoal = async (
    initial: ReleaseWorkflowCurrent,
    goal: WorkflowGoal,
    intent: WorkflowIntent,
    idempotencyKey: string,
    signal: AbortSignal,
    extra: Pick<ContinueReleaseWorkflowRequest, "answers" | "approval"> = {},
    onOperation?: (current: ReleaseWorkflowCurrent | null) => void | Promise<void>,
  ): Promise<ReleaseWorkflowCurrent> => {
    if (goal === "uploaded" && !mutationsAllowed) {
      throw new Error("Tracker submission is unavailable in this runtime.");
    }
    let current = initial;
    // Follow-on stages retain the recorded waiver; an explicit false requests a fresh remote check.
    let nextIntent: WorkflowIntent = {
      ...intent,
      skipRemoteDuplicates: intent.skipRemoteDuplicates ?? initial.dupes?.skipRemote,
    };
    for (let transition = 0; transition < 32; transition += 1) {
      if (activeAuthority.current.workflowID !== current.workflow.id) {
        throw new DOMException("Active input changed.", "AbortError");
      }
      const expectedSlot = activeSlotAuthority();
      if (cancellation.current?.controller.signal === signal) {
        await awaitWorkflowCommand(current, signal, expectedSlot);
      }
      await onOperation?.(null);
      if (signal.aborted) throw new DOMException("Preparation canceled.", "AbortError");
      const continued = await activePorts.workflow.continue(
        {
          authority: {
            workflowId: current.workflow.id,
            expectedRevision: current.workflow.revision,
          },
          goal,
          intent: { interaction: "interactive", ...nextIntent },
          idempotencyKey,
          ...extra,
        },
        signal,
      );
      if (signal.aborted || !activeSlotMatches(expectedSlot)) {
        throw new DOMException("Active input changed.", "AbortError");
      }
      dismissedWorkflowOperations.current.delete(signal);
      await onOperation?.(continued);
      const next = await awaitWorkflowCommand(continued, signal, expectedSlot);
      // Each dry run or live-upload review owns one assessment; retries are explicit.
      if (
        (goal === "dry_run" || goal === "upload_reviewed") &&
        next.dryRun &&
        (next.dryRun.id !== current.dryRun?.id || next.dryRun.revision !== current.dryRun?.revision)
      ) {
        return next;
      }
      if (next.workflow.revision === current.workflow.revision) return next;
      current = next;
      // Review decisions acknowledge one assessment; a refresh requires another review.
      const {
        correctionPatch: _acceptedPatch,
        duplicateDecisions: _reviewedDecisions,
        staffTokenConfirmations: _reviewedTokens,
        ...remainingIntent
      } = nextIntent;
      nextIntent = remainingIntent;
      if (nextIntent.preparation && current.factInstructions) {
        nextIntent = {
          ...nextIntent,
          preparation: preparationWithEffectiveCorrections(
            nextIntent.preparation,
            current.factInstructions.instructions,
          ),
        };
      }
      if (
        current.release &&
        current.factInstructions &&
        current.release.factInstructions.id === current.factInstructions.id &&
        current.release.factInstructions.revision === current.factInstructions.revision
      ) {
        const {
          factInstructions: _acceptedFacts,
          preparation: _acceptedPreparation,
          ...goalIntent
        } = nextIntent;
        nextIntent = goalIntent;
      }
    }
    throw new Error("Release workflow continuation exceeded the transition limit.");
  };

  const dispatchPlaylistAction = (
    current: ReleaseWorkflowCurrent,
    sourcePath: string,
    commandRevision: number,
    correlationID: string,
  ) => {
    const action = current.workflow.requiredActions?.find(
      (candidate) => candidate.kind === "select_playlist" && candidate.status === "pending",
    );
    if (!action) return false;
    dispatch({
      type: "playlist_required",
      sourcePath,
      commandRevision,
      correlationID,
      candidates: (action.options || []).map((option) =>
        option.playlist
          ? { ...option.playlist, items: [...option.playlist.items] }
          : {
              id: option.value,
              discId: "",
              discName: "",
              file: option.label || option.value,
              duration: 0,
              items: [],
              score: 0,
              edition: "",
            },
      ),
      error: "",
    });
    return true;
  };

  const reloadBackendWorkflow = async (
    preserveInputDraft = false,
    completedController?: AbortController,
  ): Promise<boolean> => {
    if (controllers.current.activeInput) return false;
    const controller = new AbortController();
    controllers.current.activeInput = controller;
    const capturedInputEditRevision = stateRef.current.inputEditRevision;
    // Correction choices can exist before the first prepared release.
    const preserveCurrentDraft =
      preserveInputDraft || stateRef.current.preparationDirty || stateRef.current.correctionDirty;
    const draftInputID = stateRef.current.activeInput.inputID;
    const draftSourceVersion = stateRef.current.activeInput.sourceVersion;
    const keepLocalDraft = (snapshot: ActiveInputSnapshot) =>
      preserveCurrentDraft &&
      (snapshot.inputId || "") === draftInputID &&
      (snapshot.sourceVersion || "") === draftSourceVersion;
    const completionStatus = () => {
      const workflowController = controllers.current.workflow;
      const preparationController = controllers.current.preparation;
      return (workflowController && workflowController !== completedController) ||
        (preparationController && preparationController !== completedController)
        ? "running"
        : "ready";
    };
    try {
      const snapshot = await activePorts.activeInput.get(controller.signal);
      if (controller.signal.aborted) return false;
      if (!snapshot.current) {
        return applyActiveInputSnapshot(
          snapshot,
          completionStatus(),
          capturedInputEditRevision,
          keepLocalDraft(snapshot),
        );
      }
      if (
        !applyActiveInputSnapshot(
          snapshot,
          "running",
          capturedInputEditRevision,
          keepLocalDraft(snapshot),
        )
      ) {
        return false;
      }
      const current = await awaitWorkflowCommand(snapshot.current, controller.signal);
      if (controller.signal.aborted) return false;
      const accepted = applyActiveInputSnapshot(
        { ...snapshot, current },
        completionStatus(),
        capturedInputEditRevision,
        keepLocalDraft(snapshot),
      );
      const sourcePath = current.release?.release.Source.SourcePath || "";
      if (accepted && sourcePath) {
        preparationRevision.current = Math.max(
          preparationRevision.current,
          current.workflow.revision,
        );
        lastPreparation.current = {
          operation: "prepare",
          sourcePath,
          intent: workflowPreparationIntent(current),
        };
      }
      // Composite stages can advance the workflow past the failed operation's revision.
      // Restore its checkpointed failure after Input hydration has settled.
      const operation = current.operation;
      if (
        accepted &&
        current.workflow.status === "failed" &&
        operation?.command === "composite_upload" &&
        isFailedWorkflowOperation(operation)
      ) {
        const failure = operation.failures?.[0]?.failure;
        throw failure
          ? workflowOperationFailureError(failure)
          : new Error(operation.message || `Workflow operation ${operation.status}.`);
      }
      return true;
    } catch (error) {
      if (!controller.signal.aborted) {
        dispatch({
          type: "workflow_view_failed",
          error: errorText(error),
          failure: operationFailureFromError(error),
        });
      }
      return false;
    } finally {
      if (controllers.current.activeInput === controller) delete controllers.current.activeInput;
      finishCancellation(
        controller.signal,
        false,
        "Cancellation could not be confirmed. Work may still be running; reload to review it or retry Cancel.",
      );
    }
  };

  const startBackendWorkflow = async (
    input: PrepareInput,
    update: PendingInputUpdate = {
      inputEditRevision: state.inputEditRevision,
      correctionDirty: state.correctionDirty,
      resetFields: state.correctionResetFields,
      confirmFields: state.correctionConfirmFields,
      valueFields: state.correctionValueFields,
      trackerInputAnswers: state.trackerInputAnswers,
      selectedTrackers: state.selectedTrackers,
    },
    attempt?: Readonly<{
      correlationID: string;
      controller: AbortController;
      reuseVerifiedSource?: boolean;
    }>,
  ): Promise<ReleaseWorkflowCurrent | null> => {
    if (activeAuthority.current.state === "recovering" && !hasOpaqueRecoveringInput()) return null;
    if (controllers.current.workflow) return null;
    abortController("activeInput");
    const controller = attempt?.controller ?? new AbortController();
    controllers.current.workflow = controller;
    resetCancellationFeedback(controller);
    dispatch({ type: "active_input_loading" });
    const commandID =
      attempt?.correlationID || timestampedCommandID("workflow", state.commandRevision);
    openingRequest.current = { controller, commandID };
    const expectedRevision = activeAuthority.current.revision;
    lastWorkflowError.current = null;
    try {
      const previous = workflowView.current;
      const correctionPatch =
        update.correctionDirty && previous
          ? correctionPatchFor(previous, preparationIntentFromInput(input), update)
          : undefined;
      const preparation = workflowPrepareInput(input);
      const intent: WorkflowIntent = {
        ...(correctionPatch ? { correctionPatch } : {}),
        ...(correctionPatch
          ? {}
          : { factInstructions: workflowFactInstructions(input.Instructions) }),
        preparation: correctionPatch ? preparationWithoutFactCorrections(preparation) : preparation,
        trackerIds: [...update.selectedTrackers],
      };
      const snapshot = await activePorts.activeInput.open(
        {
          expectedRevision,
          ...(correctionPatch && attempt?.reuseVerifiedSource ? { reuseVerifiedSource: true } : {}),
          request: {
            goal: "input_ready",
            intent,
            idempotencyKey: commandID,
          },
        },
        controller.signal,
      );
      if (openingRequest.current?.controller === controller) openingRequest.current = null;
      if (
        controller.signal.aborted ||
        !applyActiveInputSnapshot(
          snapshot,
          "running",
          update.inputEditRevision,
          false,
          preparationIntentFromInput(input),
          input.SourcePath,
          update.selectedTrackers,
        ) ||
        !snapshot.current
      ) {
        return null;
      }
      const created = await awaitWorkflowCommand(snapshot.current, controller.signal);
      let continuationIntent: WorkflowIntent = { ...intent, correctionPatch: undefined };
      if (correctionPatch && created.factInstructions && continuationIntent.preparation) {
        continuationIntent = {
          ...continuationIntent,
          preparation: preparationWithEffectiveCorrections(
            continuationIntent.preparation,
            created.factInstructions.instructions,
          ),
        };
      }
      const prepared = await continueBackendGoal(
        created,
        "input_ready",
        continuationIntent,
        commandID,
        controller.signal,
      );
      releaseWorkflowController(controller);
      if (controller.signal.aborted) return null;
      return prepared;
    } catch (error) {
      if (cancellation.current?.controller === controller) await cancellation.current.opening;
      releaseWorkflowController(controller);
      lastWorkflowError.current = error;
      if (!controller.signal.aborted) {
        failBackendWorkflow(error, controller);
        if (operationFailureFromError(error)?.Recovery === "review_again") {
          await reloadBackendWorkflow(true, controller);
        }
      }
      return null;
    } finally {
      if (openingRequest.current?.controller === controller) openingRequest.current = null;
      releaseWorkflowController(controller);
    }
  };

  const runBackendWorkflow = async (
    execute: (
      current: ReleaseWorkflowCurrent,
      commandID: string,
      signal: AbortSignal,
      updateAuthority: (current: ReleaseWorkflowCurrent) => void,
    ) => Promise<ReleaseWorkflowCurrent>,
    callbacks: WorkflowCommandCallbacks = {},
    previousController?: AbortController,
  ): Promise<boolean> => {
    if (activeAuthority.current.state === "recovering") return false;
    if (!workflowView.current || controllers.current.workflow) return false;
    const controller = new AbortController();
    controllers.current.workflow = controller;
    resetCancellationFeedback(controller, previousController);
    dispatch({ type: "active_input_loading" });
    const commandID = `workflow-${Date.now().toString(36)}-${workflowView.current.workflow.revision.toString(36)}`;
    let commandAuthority = {
      ...backendCommandAuthority(commandID, workflowView.current),
      operationID: "",
      operationSequence: 0,
    };
    callbacks.onStart?.(commandAuthority);
    try {
      const initial = await execute(
        workflowView.current,
        commandID,
        controller.signal,
        (current) => {
          // Intermediate preparation can advance authority before a later request fails.
          commandAuthority = backendCommandAuthority(commandID, current);
        },
      );
      commandAuthority = backendCommandAuthority(commandID, initial);
      const current = await awaitWorkflowCommand(initial, controller.signal);
      releaseWorkflowController(controller);
      if (controller.signal.aborted) return false;
      acceptWorkflowCurrent(current);
      callbacks.onSuccess?.(current, commandAuthority);
      return true;
    } catch (error) {
      releaseWorkflowController(controller);
      if (controller.signal.aborted) {
        callbacks.onAbort?.(commandAuthority);
      } else {
        const failureAuthority = commandFailureAuthorityFromError(error);
        if (failureAuthority?.workflowID === commandAuthority.workflowID) {
          const { current: _failedCurrent, ...authority } = failureAuthority;
          commandAuthority = {
            commandID,
            ...authority,
          };
        }
        callbacks.onError?.(error, commandAuthority);
        failBackendWorkflow(error, controller);
      }
      return false;
    } finally {
      releaseWorkflowController(controller);
    }
  };

  const reconcileRecoveryAction = async (action: RequiredAction): Promise<boolean> => {
    const current = workflowView.current;
    if (
      (activeAuthority.current.state !== "recovering" &&
        activeAuthority.current.state !== "active") ||
      !runtimeInfoReady ||
      !current ||
      controllers.current.activeInput ||
      action.kind !== "reconcile_submission" ||
      !action.options?.some((option) => option.value === "not_completed")
    ) {
      return false;
    }
    const retainedAction = current.workflow.requiredActions?.find(
      (candidate) =>
        candidate.id === action.id &&
        candidate.kind === "reconcile_submission" &&
        candidate.status === "pending",
    );
    if (!retainedAction) return false;

    const controller = new AbortController();
    controllers.current.activeInput = controller;
    dispatch({ type: "active_input_loading" });
    const commandID = timestampedCommandID("workflow-reconcile", current.workflow.revision);
    try {
      const snapshot = await activePorts.activeInput.reconcile(
        {
          authority: {
            workflowId: current.workflow.id,
            expectedRevision: current.workflow.revision,
          },
          answer: {
            actionId: retainedAction.id,
            workflowRevision: current.workflow.revision,
            selectedValues: ["not_completed"],
          },
          idempotencyKey: commandID,
        },
        controller.signal,
      );
      if (controller.signal.aborted) return false;
      // Reconciliation can finish before the previous command's terminal poll.
      return applyActiveInputSnapshot(
        snapshot,
        controllers.current.workflow ? "running" : "ready",
        stateRef.current.inputEditRevision,
      );
    } catch (error) {
      if (!controller.signal.aborted) {
        dispatch({
          type: "workflow_view_failed",
          error: errorText(error),
          failure: operationFailureFromError(error),
        });
      }
      return false;
    } finally {
      if (controllers.current.activeInput === controller) delete controllers.current.activeInput;
    }
  };

  const cancelCandidatePreparation = (
    attempt: NonNullable<typeof candidateAttempt.current>,
  ): Promise<boolean> => {
    if (attempt.operation)
      return cancelAcceptedCandidate(
        attempt,
        attempt.operation.workflowID,
        attempt.operation.status,
      );
    if (!attempt.cancelRequested) {
      attempt.cancelRequested = true;
      setCancellationView({ pending: true, retry: false, message: "" });
      // Acceptance and confirmation share one cancellation deadline.
      attempt.cancellationTimeout = window.setTimeout(() => {
        if (attempt.cancellationController) {
          attempt.cancellationController.abort();
          return;
        }
        if (candidateAttempt.current !== attempt || attempt.controller.signal.aborted) return;
        attempt.controller.abort();
        dispatch({
          type: "preparation_failed",
          sourcePath: attempt.sourcePath,
          commandRevision: attempt.commandRevision,
          correlationID: attempt.correlationID,
          error:
            "Could not confirm cancellation; inspection may still be running. Refresh the workflow before retrying.",
          failure: null,
        });
      }, 30_000);
    }
    return attempt.settled.then(() => attempt.cancellation || false);
  };

  const cancelBackendWorkflow = (): Promise<boolean> => {
    const candidate = candidateAttempt.current;
    if (candidate && candidate.controller === controllers.current.preparation)
      return cancelCandidatePreparation(candidate);
    const pending = cancellation.current;
    if (pending) {
      if (pending.requestFailed) {
        const observed = observedOperations.current.get(pending.controller.signal);
        if (observed && activeSlotMatches(observed.slot)) {
          pending.operationID = "";
          sendCancellation(observed.workflowID, observed.operation);
        } else if (openingRequest.current?.controller === pending.controller) {
          cancelOpeningRequest();
        }
      }
      return pending.promise;
    }
    const controller =
      controllers.current.workflow ||
      controllers.current.preparation ||
      (controllers.current.activeInput &&
      observedOperations.current.has(controllers.current.activeInput.signal)
        ? controllers.current.activeInput
        : undefined);
    if (controller) {
      abortWorkflowFacets("Work canceled.", "cancelled");
      return requestCancellation(controller);
    }
    if (
      (["screenshots", "menuImages", "uploadedImages", "descriptions"] as const).some(
        (facet) => controllers.current[facet],
      )
    ) {
      abortWorkflowFacets("Work canceled.", "cancelled");
      setCancellationView({
        pending: false,
        retry: false,
        message: "Work canceled. Retained results are available for review or retry.",
      });
      return Promise.resolve(true);
    }
    const current = stateRef.current.workflowView.current;
    if (!current || !isActiveWorkflowOperation(current.operation)) return Promise.resolve(false);
    abortWorkflowFacets("Work canceled.", "cancelled");
    const observer = new AbortController();
    controllers.current.workflow = observer;
    const confirmation = requestCancellation(observer);
    void awaitWorkflowCommand(current, observer.signal)
      .catch((error: unknown) => {
        if (!observer.signal.aborted) failBackendWorkflow(error);
      })
      .finally(() => releaseWorkflowController(observer));
    return confirmation;
  };

  const checkBackendDuplicates = async (
    goal: "trackers_assessed" | "duplicates_decided" = "duplicates_decided",
  ): Promise<boolean> => {
    if (
      !workflowView.current ||
      controllers.current.workflow ||
      state.selectedTrackers.length === 0
    ) {
      return false;
    }
    const controller = new AbortController();
    controllers.current.workflow = controller;
    resetCancellationFeedback(controller);
    dispatch({ type: "active_input_loading" });
    const commandID = `workflow-dupes-${Date.now().toString(36)}-${workflowView.current.workflow.revision.toString(36)}`;
    try {
      const currentProjectionByTracker = new Map(
        (workflowView.current.projections?.projections || []).map((projection) => [
          projection.trackerId,
          projection,
        ]),
      );
      const projectionInstructions = Object.fromEntries(
        state.selectedTrackers.map((tracker) => {
          const projection = currentProjectionByTracker.get(tracker);
          const confirmationRequired = projection?.policyDecisions?.some(
            (decision) =>
              decision.code === "release_name_confirmation" &&
              decision.decision === "confirmation_required",
          );
          const retainedName =
            workflowView.current?.projectionInstructions?.instructions[tracker]?.uploadReleaseName;
          const confirmedName = confirmationRequired
            ? undefined
            : (state.releaseNameOverrides[tracker] ?? retainedName ?? undefined);
          return [
            tracker,
            {
              questionnaire: {
                ...workflowView.current?.projectionInstructions?.instructions[tracker]
                  ?.questionnaire,
                ...projection?.questionnaireAnswers,
                ...state.questionnaireAnswers[tracker],
              },
              ...(confirmedName !== undefined ? { uploadReleaseName: confirmedName } : {}),
            },
          ];
        }),
      );
      const intent = {
        trackerIds: [...state.selectedTrackers],
        projectionInstructions,
        skipRemoteDuplicates: false,
      };
      let current = await continueBackendGoal(
        workflowView.current,
        goal,
        intent,
        commandID,
        controller.signal,
      );
      if (
        goal === "trackers_assessed" &&
        workflowView.current.dupes &&
        !current.dupes &&
        !controller.signal.aborted
      ) {
        current = await continueBackendGoal(
          current,
          "duplicates_decided",
          intent,
          `${commandID}-duplicates`,
          controller.signal,
        );
      }
      releaseWorkflowController(controller);
      if (controller.signal.aborted) return false;
      acceptWorkflowCurrent(current);
      // Acknowledged submissions yield to the returned validation; later user edits remain drafts.
      dispatch({
        type: "questionnaire_answers_applied",
        current,
        submitted: state.questionnaireAnswers,
      });
      setQuestionnaireRefresh({ key: questionnaireKey, status: "ready", error: "" });
      return true;
    } catch (error) {
      releaseWorkflowController(controller);
      if (!controller.signal.aborted) failBackendWorkflow(error, controller);
      return false;
    } finally {
      releaseWorkflowController(controller);
    }
  };

  const refreshQuestionnaires = async (): Promise<boolean> => {
    const initial = workflowView.current;
    if (
      !initial ||
      controllers.current.workflow ||
      isActiveWorkflowOperation(initial.operation) ||
      !state.selectedTrackers.length
    )
      return false;
    if (state.correctionDirty || !initial.release) {
      setQuestionnaireRefresh({
        key: questionnaireKey,
        status: "error",
        error:
          "Apply Input changes and prepare the selected source before reviewing tracker questions.",
      });
      return false;
    }
    const controller = new AbortController();
    controllers.current.workflow = controller;
    questionnaireController.current = controller;
    resetCancellationFeedback(controller);
    setQuestionnaireRefresh({ key: questionnaireKey, status: "running", error: "" });
    const expectedInputContentRevision =
      state.inputEditRevision - state.trackerSelectionEditRevision;
    const trackers = [...state.selectedTrackers];
    try {
      const reconcileDuplicates =
        (initial.dupes || initial.continuation?.duplicateReusePending) &&
        !sameNames(
          trackers.filter(
            (tracker) =>
              !initial.workflow.submissionExclusions?.some(
                (exclusion) => exclusion.trackerId === tracker,
              ),
          ),
          initial.projections?.projections.map((projection) => projection.trackerId) || [],
        );
      const intent: WorkflowIntent = {
        trackerIds: trackers,
        // Selection discovers schemas; only explicit Apply/Run may submit local drafts.
        projectionInstructions: Object.fromEntries(
          trackers.map((tracker) => [
            tracker,
            {
              ...initial.projectionInstructions?.instructions[tracker],
              questionnaire: {
                ...initial.projectionInstructions?.instructions[tracker]?.questionnaire,
                ...initial.projections?.projections.find(
                  (projection) => projection.trackerId === tracker,
                )?.questionnaireAnswers,
              },
            },
          ]),
        ),
      };
      const commandID = timestampedCommandID("workflow-questions", initial.workflow.revision);
      // Replace the selection before enforcing questions owned by removed trackers.
      let current = await continueBackendGoal(
        initial,
        "trackers_projected",
        intent,
        commandID,
        controller.signal,
      );
      if (reconcileDuplicates) {
        current = await continueBackendGoal(
          current,
          "duplicates_decided",
          intent,
          `${commandID}-duplicates`,
          controller.signal,
        );
      }
      if (controller.signal.aborted) return false;
      releaseWorkflowController(controller);
      acceptWorkflowCurrent(current);
      if (
        !current.projections &&
        !trackers.every((tracker) =>
          current.workflow.submissionExclusions?.some(
            (exclusion) => exclusion.trackerId === tracker,
          ),
        )
      ) {
        setQuestionnaireRefresh({
          key: questionnaireKey,
          status: "error",
          error: "Prepare the selected source before reviewing tracker questions.",
        });
        return false;
      }
      const latest = stateRef.current;
      const inputChanged =
        expectedInputContentRevision !==
        latest.inputEditRevision - latest.trackerSelectionEditRevision;
      setQuestionnaireRefresh({
        key:
          inputChanged || sameNames(trackers, latest.selectedTrackers)
            ? questionnaireSnapshotKey(latest)
            : questionnaireKey,
        status: inputChanged ? "error" : "ready",
        error: inputChanged
          ? "Apply Input changes and prepare the selected source before reviewing tracker questions."
          : "",
      });
      return !inputChanged;
    } catch (error) {
      if (!controller.signal.aborted) {
        setQuestionnaireRefresh({
          key: questionnaireKey,
          status: "error",
          error:
            operationFailureFromError(error)?.Message ||
            "Tracker questions could not be loaded. Retry or prepare the selected source again.",
        });
        // Settle the exact failure snapshot; queued reducer updates can be newer than stateRef.
        dispatch({
          type: "workflow_current_published",
          status: "ready",
          current:
            commandFailureAuthorityFromError(error)?.current ||
            stateRef.current.workflowView.current ||
            initial,
        });
        restoreRejectedCancellation(controller);
      }
      return false;
    } finally {
      releaseWorkflowController(controller);
      if (questionnaireController.current === controller) {
        questionnaireController.current = null;
        if (controller.signal.aborted) {
          setQuestionnaireRefresh((refresh) =>
            refresh?.key === questionnaireKey && refresh.status === "running"
              ? {
                  ...refresh,
                  status: "error",
                  error: "Tracker loading canceled. Retry when ready.",
                }
              : refresh,
          );
        }
      }
    }
  };

  const reloadActiveInputRef = useRef(reloadBackendWorkflow);
  reloadActiveInputRef.current = reloadBackendWorkflow;

  useEffect(() => {
    const reloadVisible = () => {
      if (document.visibilityState !== "hidden") void reloadActiveInputRef.current();
    };
    const unsubscribe = activePorts.activeInput.subscribe(reloadVisible, (update) => {
      dispatch({ type: "source_verification_progressed", update });
    });
    const interval = window.setInterval(reloadVisible, 15_000);
    window.addEventListener("focus", reloadVisible);
    window.addEventListener("online", reloadVisible);
    document.addEventListener("visibilitychange", reloadVisible);
    void reloadActiveInputRef.current();
    return () => {
      unsubscribe();
      window.clearInterval(interval);
      window.removeEventListener("focus", reloadVisible);
      window.removeEventListener("online", reloadVisible);
      document.removeEventListener("visibilitychange", reloadVisible);
    };
  }, [activePorts.activeInput]);

  const abortController = (key: ControllerKey) => {
    controllers.current[key]?.abort();
    delete controllers.current[key];
  };

  const abortAll = () => {
    Object.values(controllers.current).forEach((controller) => controller?.abort());
    controllers.current = {};
  };

  const abortWorkflowFacets = (
    reason = "Preparation required.",
    status: "idle" | "cancelled" = "idle",
  ) => {
    (["screenshots", "menuImages", "uploadedImages", "descriptions"] as const).forEach((facet) => {
      const controller = controllers.current[facet];
      if (!controller) return;
      restoreRejectedCancellation(controller);
      controller.abort();
      delete controllers.current[facet];
      dispatch({
        type: "workflow_canceled",
        facet,
        sessionRevision: stateRef.current.sessionRevision,
        revision: stateRef.current[facet].revision,
        reason,
        status,
      });
    });
  };

  useEffect(() => abortAll, []);

  const cancelPreparation = () => {
    if (stateRef.current.preparation.status === "running") void cancelBackendWorkflow();
  };

  const releaseActiveInput = async (): Promise<boolean> => {
    if (
      activeAuthority.current.state === "empty" ||
      activeAuthority.current.state === "recovering"
    ) {
      return false;
    }
    abortController("activeInput");
    abortController("preparation");
    abortController("workflow");
    abortWorkflowFacets();
    const controller = new AbortController();
    controllers.current.activeInput = controller;
    const expectedRevision = activeAuthority.current.revision;
    dispatch({ type: "active_input_loading" });
    try {
      const snapshot = await activePorts.activeInput.release(
        { expectedRevision },
        controller.signal,
      );
      if (controller.signal.aborted) return false;
      return applyActiveInputSnapshot(snapshot, "ready", stateRef.current.inputEditRevision);
    } catch (error) {
      if (!controller.signal.aborted) {
        dispatch({
          type: "workflow_view_failed",
          error: errorText(error),
          failure: operationFailureFromError(error),
        });
        if (operationFailureFromError(error)?.Recovery === "review_again") {
          if (controllers.current.activeInput === controller)
            delete controllers.current.activeInput;
          await reloadBackendWorkflow();
        }
      }
      return false;
    } finally {
      if (controllers.current.activeInput === controller) delete controllers.current.activeInput;
    }
  };

  const recoverLegacyWorkflow = async (workflowID: string): Promise<boolean> => {
    const normalizedWorkflowID = workflowID.trim();
    if (
      (activeAuthority.current.state !== "empty" &&
        activeAuthority.current.state !== "recovering") ||
      !normalizedWorkflowID ||
      !stateRef.current.activeInput.recoveryWorkflowIDs.includes(normalizedWorkflowID) ||
      controllers.current.activeInput
    ) {
      return false;
    }
    const controller = new AbortController();
    controllers.current.activeInput = controller;
    dispatch({ type: "active_input_loading" });
    try {
      const snapshot = await activePorts.activeInput.recover(
        { workflowId: normalizedWorkflowID },
        controller.signal,
      );
      if (controller.signal.aborted) return false;
      return applyActiveInputSnapshot(snapshot, "ready", stateRef.current.inputEditRevision);
    } catch (error) {
      if (!controller.signal.aborted) {
        dispatch({
          type: "workflow_view_failed",
          error: errorText(error),
          failure: operationFailureFromError(error),
        });
      }
      return false;
    } finally {
      if (controllers.current.activeInput === controller) delete controllers.current.activeInput;
    }
  };

  const selectSource = (value: string) => {
    if (controllers.current.preparation || controllers.current.workflow)
      void cancelBackendWorkflow();
    dispatch({ type: "draft_changed", value });
  };

  const executePreparation = async (
    operation: "prepare" | "reset" | "candidate",
    sourcePath: string,
    intent: PreparationIntent,
    controls: Readonly<{
      confirmBDMVRescan: boolean;
      captureHDRMetadata?: boolean;
      acceptPendingInput?: boolean;
      blurayDetails?: BlurayDetailRequest;
    }>,
    commandRevision: number,
    correlationID: string,
    controller: AbortController,
    update: PendingInputUpdate,
  ): Promise<boolean> => {
    try {
      const input = preparationInputForWorkflow(
        sourcePath,
        intent,
        controls.confirmBDMVRescan,
        controls.captureHDRMetadata,
      );
      const pendingPlaylist = workflowView.current?.workflow.requiredActions?.some(
        (action) => action.kind === "select_playlist" && action.status === "pending",
      );
      let current: ReleaseWorkflowCurrent | null;
      if (operation === "candidate") {
        const previous = workflowView.current;
        if (!previous?.release || previous.release.release.Source.SourcePath !== sourcePath) {
          throw new Error("Blu-ray candidate selection requires the current prepared workflow.");
        }
        dispatch({ type: "active_input_loading" });
        const nonce = Array.from(crypto.getRandomValues(new Uint32Array(4)), (value) =>
          value.toString(36),
        ).join("-");
        const commandID = `workflow-candidate-${nonce}-${previous.workflow.revision.toString(36)}`;
        const candidateInput = workflowPrepareInput({
          ...input,
          Controls: {
            ...input.Controls!,
            ...(controls.blurayDetails ? { BlurayDetails: controls.blurayDetails } : {}),
          },
          Force: true,
        });
        current = await continueBackendGoal(
          previous,
          "input_ready",
          {
            ...(update.correctionDirty
              ? { correctionPatch: correctionPatchFor(previous, intent, update) }
              : {}),
            preparation: preparationWithoutFactCorrections(candidateInput),
            trackerIds: [...update.selectedTrackers],
          },
          commandID,
          controller.signal,
          {},
          async (continued) => {
            const attempt = candidateAttempt.current;
            if (!attempt || attempt.controller !== controller) return;
            if (!continued) {
              attempt.operation = null;
              if (attempt.cancelRequested) {
                controller.abort();
                dispatch({ type: "preparation_cancelled", correlationID });
              }
              return;
            }
            const acceptedID = continued.preparationOperationId;
            const started =
              acceptedID && continued.operation?.id !== acceptedID
                ? await activePorts.workflow.operation(
                    continued.workflow.id,
                    acceptedID,
                    controller.signal,
                  )
                : continued.operation;
            if (candidateAttempt.current !== attempt || controller.signal.aborted) return;
            if (acceptedID && (started?.id !== acceptedID || started.operation !== "preparation")) {
              throw new Error("Could not identify the accepted inspection operation.");
            }
            if (
              started?.operation === "preparation" &&
              continued.preparationOperationId === started.id
            ) {
              attempt.operation = { workflowID: continued.workflow.id, status: started };
              setCandidateOperation({ workflowID: continued.workflow.id, operationID: started.id });
            }
            if (attempt.cancelRequested) {
              if (attempt.operation) {
                await cancelAcceptedCandidate(
                  attempt,
                  attempt.operation.workflowID,
                  attempt.operation.status,
                );
              } else {
                controller.abort();
                dispatch({ type: "preparation_cancelled", correlationID });
              }
            }
          },
        );
      } else if (operation === "reset") {
        const previous = workflowView.current;
        if (!previous?.release || previous.release.release.Source.SourcePath !== sourcePath) {
          throw new Error("Reset requires the current prepared workflow.");
        }
        current = await startBackendWorkflow({ ...input, Force: true }, update, {
          correlationID,
          controller,
        });
      } else if (intent.playlist.Set && pendingPlaylist && workflowView.current) {
        dispatch({ type: "active_input_loading" });
        const commandID = `workflow-playlist-${Date.now().toString(36)}-${workflowView.current.workflow.revision.toString(36)}`;
        const playlistInput = workflowPrepareInput(input);
        current = await continueBackendGoal(
          workflowView.current,
          "input_ready",
          {
            ...(update.correctionDirty
              ? {
                  correctionPatch: correctionPatchFor(workflowView.current, intent, update),
                }
              : {}),
            preparation: preparationWithoutFactCorrections(playlistInput),
            trackerIds: [...update.selectedTrackers],
          },
          commandID,
          controller.signal,
        );
      } else {
        current = await startBackendWorkflow(input, update, {
          correlationID,
          controller,
          reuseVerifiedSource: !controls.acceptPendingInput,
        });
      }
      if (!current) {
        throw (
          lastWorkflowError.current || new Error("Canonical workflow preparation did not complete.")
        );
      }
      if (dispatchPlaylistAction(current, sourcePath, commandRevision, correlationID)) {
        publishWorkflowCurrent(current, "ready");
        return Boolean(controls.acceptPendingInput && !controller.signal.aborted);
      }
      if (
        pendingCorrectionReview(current) ||
        current.workflow.requiredActions?.some(
          (action) => action.kind === "select_torrent_source" && action.status === "pending",
        )
      ) {
        const accepted = applyActiveInputSnapshot(
          activeSnapshotWithCurrent(current),
          "ready",
          update.inputEditRevision,
          false,
          intent,
          sourcePath,
          update.selectedTrackers,
        );
        return Boolean(controls.acceptPendingInput && accepted && !controller.signal.aborted);
      }
      const trackerInputAnswers = selectedTrackerInputAnswers(
        update.trackerInputAnswers,
        update.selectedTrackers,
      );
      let trackerInputsAccepted = false;
      if (Object.keys(trackerInputAnswers).length > 0) {
        if (!current.inputReadiness || !current.release) {
          throw new Error(
            "Fact corrections were saved, but tracker Input answers need refreshed readiness.",
          );
        }
        const commandID = `workflow-input-answers-${Date.now().toString(36)}-${current.workflow.revision.toString(36)}`;
        current = await continueBackendGoal(
          current,
          "input_ready",
          { trackerInputAnswers },
          commandID,
          controller.signal,
        );
        trackerInputsAccepted = true;
      }
      const preview = metadataPreviewFromWorkflow(current);
      if (!preview) throw new Error("Workflow release snapshot is unavailable.");
      if (
        !applyActiveInputSnapshot(
          activeSnapshotWithCurrent(current),
          "ready",
          update.inputEditRevision,
          false,
          intent,
          sourcePath,
          update.selectedTrackers,
          trackerInputsAccepted,
        )
      ) {
        return false;
      }
      return !controller.signal.aborted;
    } catch (error) {
      const cancellation =
        candidateAttempt.current?.controller === controller
          ? candidateAttempt.current.cancellation
          : null;
      if (cancellation) {
        await cancellation;
        return false;
      }
      if (!controller.signal.aborted) {
        restoreRejectedCancellation(controller);
        const pendingCancel =
          candidateAttempt.current?.controller === controller &&
          candidateAttempt.current.cancelRequested;
        dispatch({
          type: "preparation_failed",
          sourcePath,
          commandRevision,
          correlationID,
          error: pendingCancel
            ? "Could not confirm cancellation; inspection may still be running. Refresh the workflow before retrying."
            : errorText(error),
          failure: operationFailureFromError(error),
        });
      }
      return false;
    } finally {
      if (controllers.current.preparation === controller) delete controllers.current.preparation;
      finishCancellation(
        controller.signal,
        false,
        "Cancellation could not be confirmed. Work may still be running; reload to review it or retry Cancel.",
      );
    }
  };

  const runPreparationFor = async (
    operation: "prepare" | "reset",
    requestedSource: string,
    requestedIntent: PreparationIntent,
    controls: Readonly<{
      confirmBDMVRescan: boolean;
      captureHDRMetadata?: boolean;
      acceptPendingInput?: boolean;
    }> = {
      confirmBDMVRescan: false,
    },
  ): Promise<boolean> => {
    if (activeAuthority.current.state === "recovering" && !hasOpaqueRecoveringInput()) return false;
    const sourcePath = requestedSource.trim();
    if (!sourcePath) return false;
    if (sourcePath !== state.selectedSource) {
      dispatch({ type: "draft_changed", value: sourcePath });
    }
    abortController("preparation");
    abortController("workflow");
    abortWorkflowFacets();
    const controller = new AbortController();
    controllers.current.preparation = controller;
    resetCancellationFeedback(controller);
    const commandRevision = Math.max(preparationRevision.current + 1, state.commandRevision + 1);
    preparationRevision.current = commandRevision;
    const correlationID = `preparation-${Date.now().toString(36)}-${commandRevision.toString(36)}`;
    const intent = cloneIntent(requestedIntent);
    const existingSource = sourcePath === state.selectedSource;
    const sourceChanged = Boolean(state.selectedSource) && !existingSource;
    const inputEditRevision = state.inputEditRevision;
    const update: PendingInputUpdate = {
      inputEditRevision,
      correctionDirty: existingSource ? state.correctionDirty : false,
      resetFields: existingSource ? state.correctionResetFields.map((field) => ({ ...field })) : [],
      confirmFields: existingSource
        ? state.correctionConfirmFields.map((field) => ({ ...field }))
        : [],
      valueFields: existingSource ? state.correctionValueFields.map((field) => ({ ...field })) : [],
      trackerInputAnswers: sourceChanged
        ? {}
        : Object.fromEntries(
            Object.entries(state.trackerInputAnswers).map(([tracker, answers]) => [
              tracker,
              { ...answers },
            ]),
          ),
      selectedTrackers: sourceChanged
        ? [...normalizedDefaultTrackers]
        : [...state.selectedTrackers],
    };
    lastPreparation.current = {
      operation,
      sourcePath,
      intent,
      captureHDRMetadata: controls.captureHDRMetadata,
    };
    dispatch({
      type: "preparation_started",
      sourcePath,
      commandRevision,
      inputEditRevision,
      correlationID,
      intent,
    });

    return executePreparation(
      operation,
      sourcePath,
      intent,
      controls,
      commandRevision,
      correlationID,
      controller,
      update,
    );
  };

  const runPreparation = (operation: "prepare" | "reset") => {
    const sourcePath = state.sourceDraft.trim() || state.selectedSource;
    const intent = hasDifferentSourceDraft(state)
      ? { ...emptyPreparationIntent(), sourceLookupURL: state.draftSourceLookup }
      : state.preparationIntent;
    return runPreparationFor(operation, sourcePath, intent);
  };

  const runCandidateAction = async (
    selection?: BluraySelection,
    details?: BlurayDetailRequest,
  ): Promise<boolean> => {
    const sourcePath = state.selectedSource.trim();
    if (!sourcePath) return false;
    abortController("preparation");
    abortWorkflowFacets();
    const controller = new AbortController();
    controllers.current.preparation = controller;
    resetCancellationFeedback(controller);
    const commandRevision = Math.max(preparationRevision.current + 1, state.commandRevision + 1);
    preparationRevision.current = commandRevision;
    const correlationID = `preparation-${Date.now().toString(36)}-${commandRevision.toString(36)}`;
    let settle!: () => void;
    const attempt: NonNullable<typeof candidateAttempt.current> = {
      controller,
      sourcePath,
      commandRevision,
      correlationID,
      cancelRequested: false,
      cancellationTimeout: null,
      cancellationController: null,
      cancellation: null,
      settled: new Promise<void>((resolve) => {
        settle = resolve;
      }),
      operation: null,
    };
    candidateAttempt.current = attempt;
    const intent = {
      ...cloneIntent(state.preparationIntent),
      ...(selection
        ? {
            bluray: selection,
            sourceLookupURL: isBluraySiteURL(state.preparationIntent.sourceLookupURL)
              ? ""
              : state.preparationIntent.sourceLookupURL,
          }
        : {}),
    };
    const update: PendingInputUpdate = {
      inputEditRevision: state.inputEditRevision,
      correctionDirty: state.correctionDirty,
      resetFields: state.correctionResetFields.map((field) => ({ ...field })),
      confirmFields: state.correctionConfirmFields.map((field) => ({ ...field })),
      valueFields: state.correctionValueFields.map((field) => ({ ...field })),
      trackerInputAnswers: Object.fromEntries(
        Object.entries(state.trackerInputAnswers).map(([tracker, answers]) => [
          tracker,
          { ...answers },
        ]),
      ),
      selectedTrackers: [...state.selectedTrackers],
    };
    dispatch({
      type: "preparation_started",
      sourcePath,
      commandRevision,
      inputEditRevision: state.inputEditRevision,
      correlationID,
      intent,
    });
    try {
      return await executePreparation(
        "candidate",
        sourcePath,
        intent,
        { confirmBDMVRescan: false, blurayDetails: details },
        commandRevision,
        correlationID,
        controller,
        update,
      );
    } finally {
      if (attempt.cancellationTimeout !== null) window.clearTimeout(attempt.cancellationTimeout);
      if (
        attempt.cancelRequested &&
        !attempt.cancellation &&
        cancellation.current?.controller !== controller
      ) {
        setCancellationView({
          pending: false,
          retry: false,
          message:
            "Inspection cancellation ended. Refresh the workflow to confirm its status before retrying.",
        });
      }
      if (candidateAttempt.current === attempt) candidateAttempt.current = null;
      settle();
    }
  };

  const beginWorkflow = (
    facet: WorkflowFacet,
    unavailableReason = "",
    previousController?: AbortController,
  ): WorkflowCommand | null => {
    if (controllers.current[facet]) return null;
    const revision = Math.max(
      (workflowRevisions.current[facet] || 0) + 1,
      state[facet].revision + 1,
    );
    workflowRevisions.current[facet] = revision;
    dispatch({ type: "workflow_started", facet, sessionRevision: state.sessionRevision, revision });
    if (!state.release || unavailableReason) {
      dispatch({
        type: "workflow_failed",
        facet,
        sessionRevision: state.sessionRevision,
        revision,
        error: unavailableReason || "Prepare the selected source first.",
      });
      return null;
    }
    const controller = new AbortController();
    controllers.current[facet] = controller;
    resetCancellationFeedback(controller, previousController);
    return {
      controller,
      release: { ...state.release },
      sessionRevision: state.sessionRevision,
      revision,
    };
  };

  const failWorkflow = (facet: WorkflowFacet, command: WorkflowCommand, error: unknown) => {
    if (!command.controller.signal.aborted) {
      const fallbackMessage: Readonly<Record<WorkflowFacet, string>> = {
        screenshots: "Screenshot request failed. Retry the request.",
        menuImages: "DVD menu image request failed. Retry the request.",
        uploadedImages: "Image hosting request failed. Retry the request.",
        descriptions: "Description request failed. Retry the request.",
      };
      dispatch({
        type: "workflow_failed",
        facet,
        sessionRevision: command.sessionRevision,
        revision: command.revision,
        error: operationFailureFromError(error)?.Message || fallbackMessage[facet],
      });
      restoreRejectedCancellation(command.controller);
    }
  };

  const finishWorkflow = (facet: WorkflowFacet, command: WorkflowCommand) => {
    if (controllers.current[facet] === command.controller) delete controllers.current[facet];
  };

  const screenshotCommandCallbacks = (
    expectsMediaOperation = false,
    action: ScreenshotAction = "edit",
  ): WorkflowCommandCallbacks => ({
    onAbort: (authority) =>
      setScreenshotCommand((command) =>
        command?.commandID === authority.commandID ? null : command,
      ),
    onError: (error, authority) =>
      setScreenshotCommand({
        ...authority,
        action,
        status: "error",
        message:
          operationFailureFromError(error)?.Message ||
          "Screenshot request failed. Retry the request.",
      }),
    onStart: (authority) => {
      dispatch({ type: "screenshot_command_started" });
      setScreenshotCommand({
        ...authority,
        action,
        status: "running",
        message: "",
      });
    },
    onSuccess: (current, authority) => {
      const operation = current.operation;
      if (
        expectsMediaOperation &&
        operation?.operation === "media" &&
        isFailedWorkflowOperation(operation)
      ) {
        setScreenshotCommand({
          ...authority,
          action,
          operationID: operation.id,
          operationSequence: operation.sequence,
          workflowID: current.workflow.id,
          workflowRevision: current.workflow.revision,
          status: "error",
          message:
            (operation.failures || []).map((failure) => failure.failure.Message).join(" ") ||
            operation.message ||
            `Screenshot operation ${operation.status}.`,
        });
        return;
      }
      setScreenshotCommand(null);
    },
  });

  const loadScreenshotPlan = async (): Promise<boolean> => {
    // Authority invalidation can replace a plan request without accepting a new operation.
    const previousController = controllers.current.screenshots;
    if (state.screenshots.status !== "running") abortController("screenshots");
    let current = workflowView.current;
    if (!current) return false;
    if (current.continuation.comparisonRestorePending) {
      if (controllers.current.screenshots) return false;
      const restored = await runBackendWorkflow(
        async (value, commandID, signal) => {
          current = await continueBackendGoal(value, "media_ready", {}, commandID, signal);
          return current;
        },
        screenshotCommandCallbacks(false, "comparison"),
        previousController,
      );
      if (!restored) return false;
    }
    setScreenshotCommand(null);
    const command = beginWorkflow("screenshots", ordinaryMediaReason, previousController);
    if (!command) return false;
    setScreenshotLocalAction("plan");
    try {
      const workflowPlan = await activePorts.workflow.mediaPlan(
        current.workflow.id,
        command.controller.signal,
      );
      const latest = stateRef.current.workflowView.current;
      if (command.controller.signal.aborted || latest?.workflow.id !== current.workflow.id)
        return false;
      const applicable = latest.workflow.revision > current.workflow.revision ? latest : current;
      if (!sameScreenshotPlanAuthority(current, applicable)) return false;
      if (
        workflowPlan.workflowId !== applicable.workflow.id ||
        workflowPlan.revision > applicable.workflow.revision ||
        workflowPlan.release.id !== applicable.workflow.release?.id ||
        workflowPlan.release.revision !== applicable.workflow.release?.revision ||
        workflowPlan.projectionSet.id !== applicable.workflow.trackerProjections?.id ||
        workflowPlan.projectionSet.revision !== applicable.workflow.trackerProjections?.revision
      ) {
        dispatch({
          type: "workflow_failed",
          facet: "screenshots",
          sessionRevision: command.sessionRevision,
          revision: command.revision,
          error: "The prepared release or eligible trackers changed. Load suggestions again.",
        });
        return false;
      }
      const selectedArtifactIDs = (applicable.media?.artifacts || [])
        .filter((artifact) => artifact.kind === "screenshot" && artifact.selected)
        .sort((left, right) => (left.order || 0) - (right.order || 0))
        .map((artifact) => artifact.id);
      const plan: ScreenshotPlan = {
        SourcePath: applicable.release?.release.Source.SourcePath || "",
        SavedImagePlanID: workflowPlan.id,
        AutomaticPackScreenshots: workflowPlan.requirements?.some(
          (requirement) => requirement.automaticPackScreenshots,
        ),
        DiscType: workflowPlan.discType || "",
        Discs: (workflowPlan.discs || []).map((disc) => ({
          DiscID: disc.discId,
          DiscName: disc.discName,
          DurationSeconds: disc.durationSeconds,
          FrameRate: disc.frameRate,
          SuggestedSelections: [...(disc.suggestedSelections || [])],
        })),
        DurationSeconds: workflowPlan.durationSeconds,
        FrameRate: workflowPlan.frameRate,
        SuggestedSelections: [...(workflowPlan.suggestedSelections || [])],
        SavedTrackerImages: (workflowPlan.savedTrackerImages || []).map((image) => ({
          TrackerID: image.trackerId,
          Host: image.host,
          URL: image.url,
          PreviewURL: image.previewUrl,
        })),
        ExistingScreenshots: [],
        ExistingTrackerScreenshots: [],
        FinalSelections: [],
        TrackerImageLinks: [],
        PreviewImages: [],
        MetadataTimestamp: workflowPlan.createdAt,
        RequiresManualFrames: (workflowPlan.suggestedSelections || []).length === 0,
      };
      dispatch({
        type: "screenshots_loaded",
        sessionRevision: command.sessionRevision,
        revision: command.revision,
        plan,
        reseedDrafts: !state.screenshots.planStale,
        finalSelectionArtifactIDs: selectedArtifactIDs,
      });
      // The backend projects the effective prepared collection policy, including overrides.
      // Import through the workflow so selection, deletion and URL reuse keep one owner.
      if (
        workflowPlan.autoAdoptSavedImages &&
        workflowPlan.savedTrackerImages?.length &&
        applicable.media?.savedImagePlanId !== workflowPlan.id
      ) {
        // Another facet can acquire the workflow while the plan request is pending.
        if (controllers.current.workflow) {
          dispatch({
            type: "workflow_failed",
            facet: "screenshots",
            sessionRevision: command.sessionRevision,
            revision: command.revision,
            error:
              "Existing images were not included. Finish the current action, then load suggestions to retry.",
          });
          return false;
        }
        return await runBackendWorkflow(
          (_current, commandID, signal, updateAuthority) => {
            updateAuthority(applicable);
            return continueBackendGoal(
              applicable,
              "media_ready",
              {
                media: {
                  screenshotCount: 0,
                  purpose: "final",
                  selections: [],
                  savedImagePlanId: workflowPlan.id,
                  captureDvdMenus: false,
                  maxDvdMenuItems: 0,
                },
              },
              commandID,
              signal,
            );
          },
          screenshotCommandCallbacks(true, "plan"),
          command.controller,
        );
      }
      return !command.controller.signal.aborted;
    } catch (error) {
      failWorkflow("screenshots", command, error);
      return false;
    } finally {
      if (controllers.current.screenshots === command.controller) setScreenshotLocalAction(null);
      finishWorkflow("screenshots", command);
    }
  };

  const generateScreenshots = async (
    purpose: ScreenshotPurpose,
    selections?: readonly ScreenshotSelection[],
  ): Promise<boolean> => {
    if (workflowView.current && purpose === "preview") {
      const requested = selections ?? state.screenshots.selections;
      const selection = requested[0];
      if (!selection) return false;
      return previewWorkflowFrame(selection.DiscID || "", selection.TimestampSeconds);
    }
    if (workflowView.current) {
      const requested = [...(selections ?? state.screenshots.selections)].map((selection) => ({
        ...selection,
        DiscID: selection.DiscID || "",
      }));
      return runBackendWorkflow(
        (current, commandID, signal) =>
          continueBackendGoal(
            current,
            "media_ready",
            {
              media: {
                screenshotCount: requested.length,
                purpose,
                selections: requested,
                savedImagePlanId:
                  selections?.length === 0 ? state.screenshots.value?.SavedImagePlanID : undefined,
                captureDvdMenus: false,
                maxDvdMenuItems: 0,
              },
            },
            commandID,
            signal,
          ),
        screenshotCommandCallbacks(true, selections?.length ? "preview_capture" : "capture"),
      );
    }
    return false;
  };

  const persistFinalScreenshotArtifacts = async (artifactIDs: readonly string[]) => {
    const normalizedArtifactIDs = Array.from(
      new Set(artifactIDs.map((artifactID) => artifactID.trim()).filter(Boolean)),
    );
    dispatch({
      type: "screenshot_final_artifacts_changed",
      artifactIDs: normalizedArtifactIDs,
    });
    if (!workflowView.current?.media || normalizedArtifactIDs.length === 0) return false;
    return runBackendWorkflow(
      (current, commandID, signal) =>
        activePorts.workflow.reorderMedia(current, normalizedArtifactIDs, commandID, signal),
      screenshotCommandCallbacks(),
    );
  };

  const removeMediaArtifacts = async (
    artifactIDs: readonly string[],
    callbacks: WorkflowCommandCallbacks = {},
  ) => {
    const normalizedArtifactIDs = Array.from(
      new Set(artifactIDs.map((artifactID) => artifactID.trim()).filter(Boolean)),
    );
    if (normalizedArtifactIDs.length === 0) return false;
    if (!workflowView.current?.media) return false;
    return runBackendWorkflow(
      (current, commandID, signal) =>
        activePorts.workflow.deleteMedia(current, normalizedArtifactIDs, commandID, signal),
      callbacks,
    );
  };

  const previewWorkflowFrame = async (
    discID: string,
    timestampSeconds: number,
  ): Promise<boolean> => {
    setScreenshotCommand(null);
    const command = beginWorkflow("screenshots", ordinaryMediaReason);
    if (!command || !workflowView.current) return false;
    setScreenshotLocalAction("preview");
    try {
      const preview = await activePorts.workflow.previewFrame(
        workflowView.current,
        discID,
        timestampSeconds,
        `preview-${workflowView.current.workflow.id}-${workflowView.current.workflow.revision}-${discID || "single"}-${timestampSeconds}`,
        command.controller.signal,
      );
      if (command.controller.signal.aborted) return false;
      dispatch({
        type: "screenshot_previewed",
        sessionRevision: command.sessionRevision,
        revision: command.revision,
        image: preview.contentUrl,
        processing: preview.processing ?? undefined,
        timestampSeconds: preview.timestampSeconds,
      });
      return !command.controller.signal.aborted;
    } catch (error) {
      failWorkflow("screenshots", command, error);
      return false;
    } finally {
      if (controllers.current.screenshots === command.controller) setScreenshotLocalAction(null);
      finishWorkflow("screenshots", command);
    }
  };

  const previewComparisonFrame = async (
    sourceID: string,
    timestampSeconds: number,
    stepDirection?: -1 | 0 | 1,
    startingPreviewID?: string,
  ): Promise<FramePreview | null> => {
    const current = workflowView.current;
    const source = current?.media?.comparisons?.sources.find(
      (candidate) => candidate.id === sourceID,
    );
    if (!current || !source || source.imported) return null;
    setScreenshotCommand(null);
    const command = beginWorkflow("screenshots", access.screenshots.reason);
    if (!command) return null;
    setScreenshotLocalAction("comparison");
    try {
      const key = `comparison-preview-${current.workflow.id}-${current.workflow.revision}-${sourceID}-${timestampSeconds}`;
      const preview = await activePorts.workflow.previewFrame(
        current,
        "",
        timestampSeconds,
        stepDirection ? key + "-" + stepDirection + "-" + (startingPreviewID ?? "") : key,
        command.controller.signal,
        sourceID,
        stepDirection,
        startingPreviewID,
      );
      if (command.controller.signal.aborted) return null;
      if (preview.comparisonSourceId !== sourceID)
        throw new Error("The preview source changed. Retry the preview.");
      setComparisonPreviews((previous) => ({
        ...previous,
        [sourceID]: {
          workflowID: current.workflow.id,
          fingerprint: source.fingerprint || "",
          rendering: comparisonPreviewRendering(source, current.media?.comparisons),
          preview,
        },
      }));
      dispatch({
        type: "comparison_previewed",
        sessionRevision: command.sessionRevision,
        revision: command.revision,
      });
      return preview;
    } catch (error) {
      failWorkflow("screenshots", command, error);
      return null;
    } finally {
      if (controllers.current.screenshots === command.controller) setScreenshotLocalAction(null);
      finishWorkflow("screenshots", command);
    }
  };

  const comparisonContext = async (
    current: ReleaseWorkflowCurrent,
    commandID: string,
    signal: AbortSignal,
  ): Promise<ReleaseWorkflowCurrent> => {
    if (current.projections || current.media) return current;
    if (!state.selectedTrackers.length)
      throw new Error("Select at least one tracker before comparison setup.");
    return continueBackendGoal(
      current,
      "trackers_projected",
      { trackerIds: [...state.selectedTrackers] },
      `${commandID}-projection`,
      signal,
    );
  };

  const discoverComparisonSource = async (sourceID: string, path: string) => {
    const current = workflowView.current;
    if (!current) return null;
    const command = beginWorkflow("screenshots", access.screenshots.reason);
    if (!command) return null;
    setScreenshotLocalAction("comparison");
    try {
      const discovery = await activePorts.workflow.discoverComparisonSource(
        current,
        sourceID,
        path,
        `comparison-discovery-${current.workflow.id}-${current.workflow.revision}-${sourceID}`,
        command.controller.signal,
      );
      if (command.controller.signal.aborted || discovery.sourceId !== sourceID) return null;
      dispatch({
        type: "comparison_discovered",
        sessionRevision: command.sessionRevision,
        revision: command.revision,
      });
      return discovery;
    } catch (error) {
      failWorkflow("screenshots", command, error);
      return null;
    } finally {
      if (controllers.current.screenshots === command.controller) setScreenshotLocalAction(null);
      finishWorkflow("screenshots", command);
    }
  };

  const editComparisons = (instructions: ComparisonInstructions): Promise<boolean> =>
    runBackendWorkflow(
      async (current, commandID, signal, updateAuthority) => {
        const projected = await comparisonContext(current, commandID, signal);
        updateAuthority(projected);
        return activePorts.workflow.editComparisons(projected, instructions, commandID, signal);
      },
      screenshotCommandCallbacks(false, "comparison"),
    );

  const loadMenuImages = async (): Promise<boolean> => {
    const command = beginWorkflow("menuImages", access.menuImages.reason);
    if (!command || !workflowView.current) return false;
    try {
      const previews = (workflowView.current.media?.artifacts || [])
        .filter((artifact) => artifact.kind === "dvd_menu")
        .map((artifact, index) => ({
          image: {
            artifactID: artifact.id,
            discID: artifact.discId,
            discName: artifact.discName,
            index: artifact.index ?? index,
            timestampSeconds: artifact.timestampSeconds || 0,
            purpose: "menu" as const,
            width: artifact.width || 0,
            height: artifact.height || 0,
            sizeBytes: artifact.sizeBytes || 0,
          },
          contentURL: activePorts.workflow.mediaURL(workflowView.current!, artifact.id),
        }));
      dispatch({
        type: "menu_images_loaded",
        sessionRevision: command.sessionRevision,
        revision: command.revision,
        images: previews,
      });
      return !command.controller.signal.aborted;
    } catch (error) {
      failWorkflow("menuImages", command, error);
      return false;
    } finally {
      finishWorkflow("menuImages", command);
    }
  };

  const loadUploadedImages = async (): Promise<boolean> => {
    const command = beginWorkflow("uploadedImages", access.uploadedImages.reason);
    if (!command || !workflowView.current) return false;
    dispatch({
      type: "uploaded_images_progress_reset",
      sessionRevision: command.sessionRevision,
      revision: command.revision,
      correlationID: "",
    });
    try {
      const media = workflowView.current.media;
      const candidates = (media?.artifacts || [])
        .filter(
          (artifact) =>
            artifact.selected &&
            (artifact.kind === "screenshot" ||
              artifact.kind === "dvd_menu" ||
              artifact.kind === "comparison"),
        )
        .map((artifact, index) => ({
          image: {
            artifactID: artifact.id,
            discID: artifact.discId,
            discName: artifact.discName,
            index: artifact.index ?? index,
            timestampSeconds: artifact.timestampSeconds || 0,
            purpose: artifact.purpose as ScreenshotPurpose,
            width: artifact.width || 0,
            height: artifact.height || 0,
            sizeBytes: artifact.sizeBytes || 0,
          },
          contentURL: activePorts.workflow.mediaURL(workflowView.current!, artifact.id),
        }));
      const failures: UploadImageHostFailure[] = (media?.hostAttempts || []).flatMap((attempt) =>
        (attempt.failures || []).map((failure) => ({
          Host: attempt.host,
          UsageScope: "workflow",
          Trackers: failure.trackerId ? [failure.trackerId] : [],
          Message: failure.failure.Message,
        })),
      );
      dispatch({
        type: "uploaded_images_loaded",
        sessionRevision: command.sessionRevision,
        revision: command.revision,
        candidates,
        uploaded: workflowUploadedImages,
        failures,
        failedHosts: media?.failedHosts || [],
      });
      return !command.controller.signal.aborted;
    } catch (error) {
      failWorkflow("uploadedImages", command, error);
      return false;
    } finally {
      finishWorkflow("uploadedImages", command);
    }
  };

  const descriptionInstructions = (current: ReleaseWorkflowCurrent): DescriptionInstructions => ({
    questionnaireAnswers: state.questionnaireAnswers,
    options: {
      RunLogLevel: state.uploadOptions.runLogLevel,
      Screens: workflowDescriptionScreenshotLimit(current),
      NoSeed: uploadOptions.noSeed,
      AudioAnalysis: false,
      AudioTracks: "primary",
      AudioImages: "both",
      SkipAutoTorrent: false,
      OnlyID: false,
      KeepFolder: false,
      KeepImages: false,
      CaptureDVDMenus: false,
      InteractionMode: "interactive",
    },
    imageHost: workflowDescriptionImageHostOverrides(current.media?.failedHosts || []),
    templateVersion: "workflow-v1",
  });

  const loadDescriptions = async (): Promise<boolean> => {
    if (!workflowView.current?.media) return false;
    if (workflowView.current.descriptions) return true;
    const completed = await runBackendWorkflow((current, commandID, signal) =>
      continueBackendGoal(
        current,
        "descriptions_ready",
        { descriptions: descriptionInstructions(current) },
        `${commandID}-descriptions`,
        signal,
      ),
    );
    if (completed) dispatch({ type: "description_dirty_cleared" });
    return completed;
  };

  // Unedited groups have no local raw entry; they keep the backend artifact source.
  const descriptionSource = (key: string): string =>
    state.descriptions.rawByGroup[key] ??
    workflowView.current?.descriptions?.descriptions.find((group) => group.groupKey === key)
      ?.source ??
    "";

  const renderDescription = async (groupKey: string): Promise<boolean> => {
    const command = beginWorkflow("descriptions", access.descriptions.reason);
    if (!command) return false;
    const key = groupKey.trim();
    const inputRevision = state.descriptions.inputRevision;
    try {
      const html = await activePorts.descriptions.render(
        descriptionSource(key),
        workflowView.current?.descriptions?.descriptions.find((group) => group.groupKey === key)
          ?.imagePreviews ?? {},
        command.controller.signal,
      );
      if (command.controller.signal.aborted) return false;
      dispatch({
        type: "description_rendered",
        sessionRevision: command.sessionRevision,
        revision: command.revision,
        inputRevision,
        groupKey: key,
        html,
      });
      return !command.controller.signal.aborted;
    } catch (error) {
      failWorkflow("descriptions", command, error);
      return false;
    } finally {
      finishWorkflow("descriptions", command);
    }
  };

  const saveDescription = async (groupKey: string, reset: boolean): Promise<boolean> => {
    const key = groupKey.trim();
    if (!key || !workflowView.current?.descriptions) return false;
    const completed = await runBackendWorkflow((current, commandID, signal) =>
      reset
        ? activePorts.workflow.resetDescriptionOverride(current, key, commandID, signal)
        : activePorts.workflow.saveDescriptionOverride(
            current,
            key,
            descriptionSource(key),
            commandID,
            signal,
          ),
    );
    if (completed) {
      dispatch({
        type: "description_dirty_cleared",
        groupKey: key,
        notice: reset ? "Description reset." : "Description saved.",
      });
    }
    return completed;
  };

  // Selected trackers are pre-dupe UI state; retained backend evidence owns the exact downstream set.
  const backendResolvedUploadIntent = (current: ReleaseWorkflowCurrent): WorkflowIntent => ({
    noSeed: uploadOptions.noSeed,
    media:
      !current.media && !requirements.needsImages
        ? { screenshotCount: 0, purpose: "final", captureDvdMenus: false }
        : undefined,
    descriptions: descriptionInstructions(current),
  });

  const hasDryRunCandidate = (current: ReleaseWorkflowCurrent) => {
    const exclusions = current.workflow.submissionExclusions || [];
    if (exclusions.length === 0) return true;
    if (state.selectedTrackers.length === 0) return false;
    const excluded = new Set(exclusions.map((item) => item.trackerId));
    return state.selectedTrackers.some((tracker) => !excluded.has(tracker));
  };

  const hasUploadEligibleTracker = (current: ReleaseWorkflowCurrent) => {
    const excluded = new Set(
      (current.workflow.submissionExclusions || []).map((item) => item.trackerId),
    );
    return canExecuteUpload(
      current.continuation?.trackerOutcomes || [],
      state.selectedTrackers,
      excluded,
      current.dryRun || null,
    );
  };

  const questionnaires = workflowQuestionnaires(workflowView.current);
  const questionnaireDirty = state.selectedTrackers.some((tracker) => {
    const accepted = questionnaires.find(
      (projection) => projection.trackerId === tracker,
    )?.questionnaireAnswers;
    return Object.entries(state.questionnaireAnswers[tracker] || {}).some(
      ([key, draft]) => draft.trim() !== (accepted?.[key] ?? "").trim(),
    );
  });

  const runDryRun = async (): Promise<boolean> => {
    if (!workflowView.current || questionnaireDirty || !hasDryRunCandidate(workflowView.current))
      return false;
    return runBackendWorkflow((current, commandID, signal) =>
      continueBackendGoal(
        current,
        "dry_run",
        backendResolvedUploadIntent(current),
        commandID,
        signal,
      ),
    );
  };

  const executeExactUpload = async (): Promise<boolean> => {
    if (!mutationsAllowed || questionnaireDirty) return false;
    if (
      !workflowView.current ||
      controllers.current.workflow ||
      !hasUploadEligibleTracker(workflowView.current)
    ) {
      return false;
    }
    const controller = new AbortController();
    controllers.current.workflow = controller;
    resetCancellationFeedback(controller);
    dispatch({ type: "active_input_loading" });
    const commandID = `workflow-upload-${Date.now().toString(36)}-${workflowView.current.workflow.revision.toString(36)}`;
    try {
      let current = workflowView.current;
      if (!current.dryRun) {
        current = await continueBackendGoal(
          current,
          "upload_reviewed",
          backendResolvedUploadIntent(current),
          `${commandID}-review`,
          controller.signal,
        );
      }
      if (!current.dryRun) {
        throw new Error("Exact upload dry run is unavailable.");
      }
      if (!hasUploadEligibleTracker(current)) {
        acceptWorkflowCurrent(current);
        return false;
      }
      const uploaded = await continueBackendGoal(
        current,
        "uploaded",
        backendResolvedUploadIntent(current),
        `${commandID}-execute`,
        controller.signal,
      );
      releaseWorkflowController(controller);
      if (controller.signal.aborted) return false;
      acceptWorkflowCurrent(uploaded);
      return true;
    } catch (error) {
      releaseWorkflowController(controller);
      if (!controller.signal.aborted) failBackendWorkflow(error, controller);
      return false;
    } finally {
      releaseWorkflowController(controller);
    }
  };

  const workflowDupeAssessment = workflowView.current?.dupes || null;
  const workflowDupeSelection =
    workflowView.current?.projections?.projections.map((projection) => projection.trackerId) || [];
  const submittedTrackers = new Set(
    (workflowView.current?.workflow.submissionExclusions || []).map(
      (exclusion) => exclusion.trackerId,
    ),
  );
  const duplicateAssessmentCurrent = sameNames(
    workflowDupeSelection,
    state.selectedTrackers.filter((tracker) => !submittedTrackers.has(tracker)),
  );
  const questionnaireRefreshPending =
    questionnaireRefresh?.status === "running" &&
    controllers.current.workflow === questionnaireController.current &&
    Boolean(questionnaireController.current);
  const questionnaireRefreshCurrent = questionnaireRefresh?.key === questionnaireKey;
  const questionnaireStatus = questionnaireRefreshPending
    ? "running"
    : questionnaireRefreshCurrent && questionnaireRefresh.status === "error"
      ? "error"
      : duplicateAssessmentCurrent &&
          ((questionnaireRefreshCurrent && questionnaireRefresh.status === "ready") ||
            (state.selectedTrackers.length > 0 &&
              state.selectedTrackers.every((tracker) => submittedTrackers.has(tracker))))
        ? "ready"
        : "idle";
  const questionnaireSnapshotCurrent =
    duplicateAssessmentCurrent &&
    questionnaireStatus !== "error" &&
    (!questionnaireRefreshPending || questionnaireRefreshCurrent);
  const gradeComparisonTrackers = questionnaireSnapshotCurrent
    ? questionnaires
        .filter(
          (projection) =>
            state.selectedTrackers.includes(projection.trackerId) &&
            [
              ...(projection.questionnaire || []),
              ...(projection.preparationQuestionnaire || []),
            ].some((field) => field.hdrGradeComparison),
        )
        .map((projection) => projection.displayName || projection.trackerId)
    : [];
  const duplicateOperation =
    workflowView.current?.operation?.operation === "duplicate_check"
      ? workflowView.current.operation
      : null;
  const duplicateStartPending = isActiveWorkflowOperation(duplicateOperation ?? undefined);
  const duplicatesReady =
    !duplicateStartPending &&
    duplicateAssessmentCurrent &&
    workflowDupeAssessment?.status === "completed";
  const projectedTrackers = workflowView.current?.projections?.projections || [];
  const requirements: TrackerWorkflowRequirements = {
    needsImages: projectedTrackers.some(
      (projection) =>
        projection.artifacts.screenshotCount > 0 ||
        projection.artifacts.dvdMenuCount > 0 ||
        projection.artifacts.imageHosting,
    ),
    needsDescriptions: projectedTrackers.some((projection) => projection.artifacts.description),
  };
  const access: Readonly<Record<ReleaseRoute, RouteAccess>> =
    state.activeInput.state === "recovering"
      ? {
          input: { available: true, reason: "" },
          trackerData: { available: false, reason: "Resolve recovery actions first." },
          hdrAnalysis: { available: false, reason: "Resolve recovery actions first." },
          audioAnalysis: { available: false, reason: "Resolve recovery actions first." },
          duplicates: { available: false, reason: "Resolve recovery actions first." },
          screenshots: { available: false, reason: "Resolve recovery actions first." },
          menuImages: { available: false, reason: "Resolve recovery actions first." },
          uploadedImages: { available: false, reason: "Resolve recovery actions first." },
          descriptions: { available: false, reason: "Resolve recovery actions first." },
          upload: { available: false, reason: "Resolve recovery actions first." },
        }
      : routeAccess(
          workflowView.current?.continuation,
          Boolean(state.preview?.TrackerData?.length),
          requirements,
          Boolean(
            workflowView.current?.release?.release.Media?.Tracks?.some(
              (track) => track.Kind === "audio",
            ),
          ),
          Boolean(workflowView.current?.release?.display.hdrTargets?.length),
          workflowView.current?.release?.release ?? null,
        );
  const ordinaryMediaGoal = workflowView.current?.continuation.availableGoals.find(
    (goal) => goal.goal === "media_ready",
  );
  const ordinaryMediaReason = ordinaryMediaGoal?.available
    ? ""
    : ordinaryMediaGoal?.reason || "Run duplicate checking before ordinary screenshot work.";
  const workflowMedia = workflowView.current?.media;
  const workflowMediaURL = (artifactID: string) =>
    workflowView.current ? activePorts.workflow.mediaURL(workflowView.current, artifactID) : "";
  const selectedScreenshotIDs = (workflowMedia?.artifacts || [])
    .filter((artifact) => artifact.kind === "screenshot" && artifact.selected)
    .sort((left, right) => (left.order || 0) - (right.order || 0))
    .map((artifact) => artifact.id);
  const workflowMenuImages = (workflowMedia?.artifacts || [])
    .filter((artifact) => artifact.kind === "dvd_menu")
    .sort((left, right) => (left.order || 0) - (right.order || 0))
    .map((artifact, index) => ({
      image: {
        artifactID: artifact.id,
        discID: artifact.discId,
        discName: artifact.discName,
        index: artifact.index ?? index,
        timestampSeconds: artifact.timestampSeconds || 0,
        purpose: "menu" as const,
        width: artifact.width || 0,
        height: artifact.height || 0,
        sizeBytes: artifact.sizeBytes || 0,
      },
      contentURL: workflowMediaURL(artifact.id),
    }));
  const workflowUploadCandidates = useMemo(() => {
    const current = workflowView.current;
    return (current?.media?.artifacts || [])
      .filter(
        (artifact) =>
          artifact.selected &&
          (artifact.kind === "screenshot" ||
            artifact.kind === "dvd_menu" ||
            artifact.kind === "comparison"),
      )
      .map((artifact, index) => ({
        image: {
          artifactID: artifact.id,
          discID: artifact.discId,
          discName: artifact.discName,
          index: artifact.index ?? index,
          timestampSeconds: artifact.timestampSeconds || 0,
          purpose: artifact.purpose as ScreenshotPurpose,
          width: artifact.width || 0,
          height: artifact.height || 0,
          sizeBytes: artifact.sizeBytes || 0,
        },
        contentURL: current ? activePorts.workflow.mediaURL(current, artifact.id) : "",
      }));
  }, [activePorts.workflow, workflowView]);
  useEffect(() => {
    dispatch({
      type: "workflow_upload_candidates_changed",
      candidates: workflowUploadCandidates,
    });
  }, [workflowUploadCandidates]);
  const selectedImageSourceIDs = new Set(
    workflowUploadCandidates.map((candidate) => candidate.image.artifactID),
  );
  const workflowUploadedImages = (workflowMedia?.artifacts || [])
    .filter(
      (artifact) =>
        artifact.kind === "hosted_image" &&
        artifact.selected &&
        (artifact.sourceUnavailable || selectedImageSourceIDs.has(artifact.source || "")),
    )
    .map((artifact) => ({
      artifactID: artifact.id,
      host: artifact.host || "",
      url: artifact.url || "",
      sizeBytes: artifact.sizeBytes || 0,
      uploadedAt: workflowMedia?.createdAt || "",
    }));
  const workflowHostFailures: UploadImageHostFailure[] = (
    workflowMedia?.hostAttempts || []
  ).flatMap((attempt) =>
    (attempt.failures || []).map((failure) => ({
      Host: attempt.host,
      UsageScope: "workflow",
      Trackers: failure.trackerId ? [failure.trackerId] : [],
      Message: failure.failure.Message,
    })),
  );

  const workflowUploadOperation = workflowView.current?.operation?.operation;
  const workflowDryRunStatus =
    workflowView.status === "running" && workflowUploadOperation === "upload_dry_run"
      ? "running"
      : workflowView.current?.dryRun
        ? "ready"
        : "idle";
  const workflowUploadStatus =
    workflowView.status === "running" && workflowUploadOperation === "upload_execute"
      ? "running"
      : workflowView.current?.uploadResult
        ? "ready"
        : workflowView.current?.workflow.status === "completed" &&
            (workflowView.current.workflow.submissionExclusions?.length || 0) > 0
          ? "ready"
          : "idle";
  const preparedRelease = workflowView.current?.release?.release;
  const preparedAudioTracks = (preparedRelease?.Media?.Tracks || []).filter(
    (track) => track.Kind === "audio",
  );
  const retainedAudioAnalysis = (() => {
    const current = workflowView.current;
    const result = current?.audioAnalysis;
    const reference = current?.workflow.audioAnalysis;
    if (
      !current?.release ||
      !result ||
      !reference ||
      reference.id !== result.id ||
      reference.revision !== result.revision ||
      result.release.Generation !== current.release.release.Generation ||
      result.release.SourcePath !== current.release.release.Source.SourcePath
    ) {
      return null;
    }
    return result;
  })();
  const activeWorkflowOperation = isActiveWorkflowOperation(workflowView.current?.operation)
    ? workflowView.current?.operation || null
    : null;
  const latestWorkflowOperation = workflowView.current?.operation;
  const latestWorkflowOperationIsActive =
    latestWorkflowOperation?.status === "queued" || latestWorkflowOperation?.status === "running";
  const audioOperation =
    latestWorkflowOperation?.operation === "analyze_audio" &&
    (latestWorkflowOperationIsActive ||
      (latestWorkflowOperation.resultRevision ?? latestWorkflowOperation.revision) >=
        (workflowView.current?.workflow.revision ?? 0))
      ? latestWorkflowOperation
      : null;
  const retainedAudioMatchesOperation = Boolean(
    audioOperation && retainedAudioAnalysis?.attemptId === audioOperation.id,
  );
  const retainedAudioError =
    retainedAudioAnalysis?.tracks
      .flatMap((track) => [
        track.failure?.message,
        ...track.artifacts.map((artifact) => artifact.failure?.message),
      ])
      .filter((message): message is string => Boolean(message))
      .join(" ") || "";
  const audioOperationError =
    (audioOperation?.failures || []).map((failure) => failure.failure.Message).join(" ") ||
    (audioOperation && isFailedWorkflowOperation(audioOperation)
      ? audioOperation.message || `Audio analysis ${audioOperation.status}.`
      : "");
  const workflowAudioFailure =
    workflowView.failure?.Operation === "analyze_audio" ? workflowView.failure : null;
  const audioCommandError =
    audioCommandFailure &&
    workflowView.current &&
    !commandFailureSuperseded(audioCommandFailure, workflowView.current)
      ? audioCommandFailure.message
      : "";
  const currentAudioError = retainedAudioMatchesOperation
    ? retainedAudioError ||
      audioOperationError ||
      workflowAudioFailure?.Message ||
      audioCommandError
    : audioOperation
      ? audioOperationError || workflowAudioFailure?.Message || audioCommandError
      : workflowAudioFailure?.Message || audioCommandError || retainedAudioError;
  const audioMutationBlockedReason =
    activeWorkflowOperation && !audioOperation
      ? `Another workflow operation (${activeWorkflowOperation.operation.replaceAll("_", " ")}) is running. Wait for it to finish before changing audio analysis.`
      : "";
  const audioAnalysisStatus = isActiveWorkflowOperation(audioOperation ?? undefined)
    ? "running"
    : (audioOperation && isFailedWorkflowOperation(audioOperation)) ||
        Boolean(workflowAudioFailure || audioCommandError) ||
        ((!audioOperation || retainedAudioMatchesOperation) &&
          retainedAudioAnalysis?.status === "failed")
      ? "error"
      : retainedAudioAnalysis
        ? "ready"
        : "idle";
  const currentScreenshotCommand =
    screenshotCommand &&
    workflowView.current &&
    screenshotCommand.workflowID === workflowView.current.workflow.id &&
    (screenshotCommand.status === "running" ||
      !commandFailureSuperseded(screenshotCommand, workflowView.current))
      ? screenshotCommand
      : null;
  const screenshotStatus =
    currentScreenshotCommand?.status === "running"
      ? "running"
      : currentScreenshotCommand?.status === "error"
        ? "error"
        : state.screenshots.status;
  const screenshotError =
    currentScreenshotCommand?.status === "error"
      ? currentScreenshotCommand.message
      : state.screenshots.status === "error"
        ? state.screenshots.error
        : "";
  const screenshotMutationBlockedReason =
    workflowView.status === "running" && screenshotStatus !== "running"
      ? activeWorkflowOperation
        ? `Another workflow operation (${activeWorkflowOperation.operation.replaceAll("_", " ")}) is running. Wait for it to finish before changing screenshots.`
        : "Another workflow operation is running. Wait for it to finish before changing screenshots."
      : "";
  const trackerInputAnswers = state.trackerInputAnswers;

  const retainedHDRAnalysis = (() => {
    const current = workflowView.current;
    const result = current?.hdrAnalysis;
    const reference = current?.workflow.hdrAnalysis;
    if (
      !current?.release ||
      !result ||
      !reference ||
      reference.id !== result.id ||
      reference.revision !== result.revision ||
      result.release.Generation !== current.release.release.Generation ||
      result.release.SourcePath !== current.release.release.Source.SourcePath
    )
      return null;
    return result;
  })();
  const hdrOperation =
    latestWorkflowOperation?.operation === "analyze_hdr" &&
    (latestWorkflowOperationIsActive ||
      (latestWorkflowOperation.resultRevision ?? latestWorkflowOperation.revision) >=
        (workflowView.current?.workflow.revision ?? 0))
      ? latestWorkflowOperation
      : null;
  const currentHDRCancellation =
    hdrCancellation?.workflowID === workflowView.current?.workflow.id &&
    hdrOperation?.id === hdrCancellation?.operationID &&
    isActiveWorkflowOperation(hdrOperation ?? undefined)
      ? hdrCancellation
      : null;
  const pendingHDRRequest = workflowView.current?.hdrPendingRequest || null;
  const hdrRetryRequest = pendingHDRRequest || retainedHDRAnalysis;
  const hdrCommandError =
    hdrCommandFailure &&
    workflowView.current &&
    !commandFailureSuperseded(hdrCommandFailure, workflowView.current)
      ? hdrCommandFailure.message
      : "";
  const hdrError =
    currentHDRCancellation?.error ||
    hdrCommandError ||
    (hdrOperation?.failures || []).map((failure) => failure.failure.Message).join(" ") ||
    retainedHDRAnalysis?.targets
      .flatMap((target) => [
        target.failure?.message,
        ...(target.formats || []).map((format) => format.failure?.message),
      ])
      .filter(Boolean)
      .join(" ") ||
    "";
  const hdrStatus = isActiveWorkflowOperation(hdrOperation ?? undefined)
    ? "running"
    : hdrError
      ? "error"
      : retainedHDRAnalysis
        ? "ready"
        : "idle";
  const hdrMutationBlockedReason =
    questionnaireRefreshPending ||
    (activeWorkflowOperation && !isActiveWorkflowOperation(hdrOperation ?? undefined))
      ? "Wait for the running workflow operation before changing HDR analysis."
      : "";
  const runHDRAnalysis = (input: HDRAnalysisGenerateInput): Promise<boolean> =>
    runBackendWorkflow(
      (current, commandID, signal) => {
        const release = current.release?.release;
        if (!release) throw new Error("Prepare the release before generating HDR analysis.");
        const instructions: HDRAnalysisInstructions = {
          release: { SourcePath: release.Source.SourcePath, Generation: release.Generation },
          targetIds: [...input.targetIDs],
          peakSource: input.peakSource,
          profileVersion:
            input.profileVersion ||
            (input.decoded?.boundarySync ||
            input.decoded?.allAudioTracks ||
            input.decoded?.videoDecoderThreads
              ? "hdr-analysis-v3"
              : "hdr-analysis-v2"),
          formats: input.formats,
          decoded: input.decoded,
          decodedRetry: input.decodedRetry,
        };
        return activePorts.workflow.analyzeHDR(current, instructions, commandID, signal);
      },
      {
        onStart: () => setHDRCommandFailure(null),
        onError: (error, authority) => {
          const failedCurrent = commandFailureAuthorityFromError(error)?.current;
          const analysis = failedCurrent?.hdrAnalysis;
          const retainedFailure =
            analysis?.attemptId === authority.operationID &&
            failedCurrent?.workflow.hdrAnalysis?.id === analysis.id &&
            failedCurrent.workflow.hdrAnalysis.revision === analysis.revision
              ? analysis.targets
                  .map((target) => target.failure?.message)
                  .filter(Boolean)
                  .join(" ")
              : "";
          setHDRCommandFailure({
            ...authority,
            message:
              operationFailureFromError(error)?.Message ||
              retainedFailure ||
              (failedCurrent
                ? "HDR analysis did not complete. Retry the failed work."
                : "HDR analysis could not start. Retry the request."),
          });
        },
      },
    );
  const runAudioAnalysis = (input: AudioAnalysisGenerateInput): Promise<boolean> =>
    runBackendWorkflow(
      (current, commandID, signal) => {
        const release = current.release?.release;
        if (!release) throw new Error("Prepare the release before generating audio analysis.");
        const instructions: AudioAnalysisInstructions = {
          release: {
            SourcePath: release.Source.SourcePath,
            Generation: release.Generation,
          },
          resourceId: input.resourceID,
          selection: input.selection,
          trackIds: [...input.trackIDs],
          variants: [...input.variants],
          profileVersion: "audio-analysis-v3",
          resourceLimits: input.resourceLimits ?? {
            decoderThreads: 2,
          },
        };
        return activePorts.workflow.analyzeAudio(current, instructions, commandID, signal);
      },
      {
        onError: (error, authority) =>
          setAudioCommandFailure({
            ...authority,
            message:
              operationFailureFromError(error)?.Message ||
              "Audio analysis could not start. Retry the request.",
          }),
        onStart: () => setAudioCommandFailure(null),
      },
    );

  const cancelHDRAnalysis = (): Promise<boolean> => {
    const operation = stateRef.current.workflowView.current?.operation;
    if (operation?.operation !== "analyze_hdr" || !isActiveWorkflowOperation(operation))
      return Promise.resolve(false);
    setHDRCommandFailure(null);
    return cancelBackendWorkflow();
  };

  const cancelAudioAnalysis = (): Promise<boolean> => {
    const operation = stateRef.current.workflowView.current?.operation;
    if (operation?.operation !== "analyze_audio" || !isActiveWorkflowOperation(operation))
      return Promise.resolve(false);
    setAudioCommandFailure(null);
    return cancelBackendWorkflow();
  };

  const disableAudioAnalysis = async (): Promise<boolean> => {
    let current = stateRef.current.workflowView.current;
    if (!current) return false;
    abortController("workflow");
    setAudioCommandFailure(null);
    const controller = new AbortController();
    controllers.current.workflow = controller;
    dispatch({ type: "active_input_loading" });
    const commandID = timestampedCommandID("audio-analysis-disable", current.workflow.revision);
    try {
      const operation = current.operation;
      if (operation?.operation === "analyze_audio" && isActiveWorkflowOperation(operation)) {
        const canceled = await activePorts.workflow.cancelOperation(
          current.workflow.id,
          operation.id,
          controller.signal,
        );
        await awaitWorkflowOperationTerminal(current.workflow.id, canceled, controller.signal);
        current = await activePorts.workflow.current(current.workflow.id, controller.signal);
      }
      const disabled = await activePorts.workflow.setAudioAnalysisEnabled(
        current,
        false,
        commandID,
        controller.signal,
      );
      if (controller.signal.aborted) return false;
      acceptWorkflowCurrent(disabled);
      setAudioCommandFailure(null);
      return true;
    } catch (error) {
      if (!controller.signal.aborted) {
        setAudioCommandFailure({
          ...backendCommandAuthority(commandID, current),
          message:
            operationFailureFromError(error)?.Message ||
            "Audio analysis could not be disabled. Retry the request.",
        });
        failBackendWorkflow(error);
      }
      return false;
    } finally {
      releaseWorkflowController(controller);
    }
  };

  const candidateDetailsCancelable = Boolean(
    candidateOperation &&
    candidateOperation.workflowID === workflowView.current?.workflow.id &&
    candidateOperation.operationID === workflowView.current?.operation?.id &&
    isActiveWorkflowOperation(workflowView.current?.operation),
  );
  const cancelCandidateDetails = () => {
    const attempt = candidateAttempt.current;
    if (!attempt?.operation || !candidateDetailsCancelable) return Promise.resolve(false);
    return cancelAcceptedCandidate(attempt, attempt.operation.workflowID, attempt.operation.status);
  };

  const currentComparisonPreviews = Object.entries(comparisonPreviews).flatMap(
    ([sourceID, retained]) => {
      const source = workflowView.current?.media?.comparisons?.sources.find(
        (candidate) => candidate.id === sourceID,
      );
      if (
        retained.workflowID !== workflowView.current?.workflow.id ||
        !source ||
        (source.fingerprint || "") !== retained.fingerprint
      )
        return [];
      return [{ sourceID, source, retained }];
    },
  );
  const session: ReleaseSession = {
    workflow: {
      view: workflowView,
      cancellation: {
        available:
          Boolean(controllers.current.workflow || controllers.current.preparation) ||
          state.preparation.status === "running" ||
          [state.screenshots, state.menuImages, state.uploadedImages, state.descriptions].some(
            (facet) => facet.status === "running",
          ) ||
          isActiveWorkflowOperation(workflowView.current?.operation),
        ...cancellationView,
      },
      cancel: cancelBackendWorkflow,
      reload: reloadBackendWorkflow,
      begin: async (input) => Boolean(await startBackendWorkflow(input)),
      project: (trackers, instructions = {}) =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            "trackers_assessed",
            { trackerIds: [...trackers], projectionInstructions: instructions },
            commandID,
            signal,
          ),
        ),
      preflight: () =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(current, "trackers_assessed", {}, commandID, signal),
        ),
      checkDuplicates: (skipRemote = false) =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            "duplicates_decided",
            { skipRemoteDuplicates: skipRemote },
            commandID,
            signal,
          ),
        ),
      decideDuplicates: (decisions: Readonly<Record<string, DupeDecision>>) =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            "duplicates_decided",
            { duplicateDecisions: decisions },
            commandID,
            signal,
          ),
        ),
      captureMedia: (instructions: MediaCaptureInstructions) =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(current, "media_ready", { media: instructions }, commandID, signal),
        ),
      generateDescriptions: (instructions: DescriptionInstructions) =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            "descriptions_ready",
            { descriptions: instructions },
            commandID,
            signal,
          ),
        ),
      dryRunUploads: () =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            "dry_run",
            backendResolvedUploadIntent(current),
            commandID,
            signal,
          ),
        ),
      executeUploads: () => executeExactUpload(),
      confirmAction: (action: RequiredAction, confirmed = true) => {
        if (action.kind === "reconcile_submission") {
          return reconcileRecoveryAction(action);
        }
        if (
          !runtimeInfoReady ||
          (action.kind !== "authorize_rules" && action.kind !== "resolve_tracker_preparation") ||
          (action.kind === "authorize_rules" &&
            !confirmed &&
            action.releaseRule !== "modified_release")
        ) {
          return Promise.resolve(false);
        }
        return runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            liveTest ||
              (action.kind === "resolve_tracker_preparation" &&
                (current.dryRun?.explicitDryRun || current.dryRun?.clientInjectionRequested))
              ? "dry_run"
              : "uploaded",
            backendResolvedUploadIntent(current),
            commandID,
            signal,
            {
              answers: [
                {
                  actionId: action.id,
                  workflowRevision: current.workflow.revision,
                  confirmed,
                },
              ],
            },
          ),
        );
      },
      selectTorrentSource: (action, selection) => {
        if (!runtimeInfoReady || action.kind !== "select_torrent_source") {
          return Promise.resolve(false);
        }
        return runBackendWorkflow(
          async (current, commandID, signal, updateAuthority) => {
            const retained = current.workflow.requiredActions?.find(
              (candidate) =>
                candidate.id === action.id &&
                candidate.kind === action.kind &&
                candidate.status === "pending" &&
                candidate.workflowRevision === action.workflowRevision &&
                candidate.options?.some((option) => option.value === selection),
            );
            if (!retained || current.workflow.revision !== retained.workflowRevision) {
              return current;
            }
            const draft = stateRef.current;
            const prepared = await continueBackendGoal(
              current,
              "input_ready",
              {},
              commandID,
              signal,
              {
                answers: [
                  {
                    actionId: retained.id,
                    workflowRevision: retained.workflowRevision,
                    selectedValues: [selection],
                  },
                ],
              },
            );
            if (
              selection === "cancel" ||
              !prepared.inputReadiness ||
              !prepared.release ||
              pendingCorrectionReview(prepared) ||
              prepared.workflow.requiredActions?.some(
                (candidate) => candidate.kind === action.kind && candidate.status === "pending",
              )
            ) {
              return prepared;
            }
            const trackerInputAnswers = selectedTrackerInputAnswers(
              draft.trackerInputAnswers,
              prepared.inputReadiness.selectedTrackerIds ?? draft.selectedTrackers,
            );
            if (Object.keys(trackerInputAnswers).length === 0) return prepared;
            updateAuthority(prepared);
            return continueBackendGoal(
              prepared,
              "input_ready",
              { trackerInputAnswers },
              `${commandID}-tracker-input`,
              signal,
            );
          },
          {
            onSuccess: (current) => {
              applyActiveInputSnapshot(
                activeSnapshotWithCurrent(current),
                "ready",
                stateRef.current.inputEditRevision,
                true,
              );
            },
          },
        );
      },
      retryFailedUploads: () => {
        if (!mutationsAllowed) return Promise.resolve(false);
        const result = workflowView.current?.uploadResult;
        if (!result) return Promise.resolve(false);
        const trackerIDs = result.results.filter(canRetrySubmission).map((item) => item.trackerId);
        if (trackerIDs.length === 0) return Promise.resolve(false);
        return runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.retryFailedUploads(
            current,
            { id: result.id, revision: result.revision },
            trackerIDs,
            state.uploadOptions.noSeed,
            commandID,
            signal,
          ),
        );
      },
      retryClientInjections: () => {
        if (!mutationsAllowed) return Promise.resolve(false);
        const result = workflowView.current?.uploadResult;
        if (!result) return Promise.resolve(false);
        const trackerIDs = result.results
          .filter(canRetryClientInjection)
          .map((item) => item.trackerId);
        if (trackerIDs.length === 0) return Promise.resolve(false);
        return runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.retryClientInjections(
            current,
            { id: result.id, revision: result.revision },
            trackerIDs,
            commandID,
            signal,
          ),
        );
      },
      invalidateTrackers: (trackerIDs, reason) =>
        runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.invalidateTrackers(current, trackerIDs, reason, commandID, signal),
        ),
    },
    identity: {
      view: {
        sessionRevision: state.sessionRevision,
        sourcePath: state.selectedSource,
        release: state.release,
        preview: state.preview,
      },
    },
    navigation: { view: { access }, open: (route) => access[route].available },
    input: {
      view: {
        sourceDraft: state.sourceDraft,
        sourceLookupURL: hasDifferentSourceDraft(state)
          ? state.draftSourceLookup
          : state.preparationIntent.sourceLookupURL,
        selectedSource: state.selectedSource,
        status: state.preparation.status,
        error: state.preparation.error || workflowView.error,
        failure: state.preparation.failure,
        activeInput: state.activeInput,
        sourceVerification: state.sourceVerification,
        candidateDetailsCancelable,
        preparationDirty: state.preparationDirty,
        correctionDirty: state.correctionDirty,
        intent: state.preparationIntent,
        corrections: workflowView.current?.corrections || null,
        correctionReview: pendingCorrectionReview(workflowView.current),
        valueFields: state.correctionValueFields,
        resetFields: state.correctionResetFields,
        confirmFields: state.correctionConfirmFields,
        trackerInputAnswers,
        selectedTrackers: state.selectedTrackers,
        preview: metadataPreviewWithBlurayDetails(state.preview, workflowView.current),
        release: workflowView.current?.release
          ? workflowViewValue(workflowView.current.release.release)
          : null,
        readiness: workflowView.current?.inputReadiness || null,
        retainedReview: workflowView.current?.inputReview
          ? workflowViewValue(workflowView.current.inputReview)
          : null,
        trackerData: state.preview?.TrackerData || [],
        source: {
          discCount: workflowView.current?.release?.release.Source.Classification?.DiscCount || 0,
          discType: workflowView.current?.release?.release.Source.Classification?.DiscType || "",
        },
        playlist: state.playlist,
        providerSearch: providerSearch.view,
      },
      searchProviders: providerSearch.search,
      cancelProviderSearch: providerSearch.cancel,
      updateSourceDraft: (value) => dispatch({ type: "draft_changed", value }),
      selectSource,
      changeSourceLookupURL: (value) => dispatch({ type: "source_lookup_changed", value }),
      changeIdentity: (value) => dispatch({ type: "identity_changed", value }),
      changeMetadata: (value) => dispatch({ type: "metadata_changed", value }),
      changeReleaseName: (value) => dispatch({ type: "release_name_changed", value }),
      resetCorrection: (field) => dispatch({ type: "correction_reset", field }),
      confirmCorrection: (field) => dispatch({ type: "correction_confirmed", field }),
      changeTrackerInputAnswer: (tracker, key, value) =>
        dispatch({ type: "tracker_input_answered", tracker, key, value }),
      changeTrackerSourceID: (tracker, value) =>
        dispatch({ type: "tracker_source_id_changed", tracker, value }),
      changePreparationPolicy: (value) => dispatch({ type: "preparation_policy_changed", value }),
      changeClientSearch: (value) => dispatch({ type: "client_search_changed", value }),
      chooseTrackers: (trackers) => dispatch({ type: "trackers_chosen", trackers }),
      choosePlaylists: (playlists, useAll) =>
        dispatch({ type: "playlist_draft_changed", playlists, useAll }),
      reviewPlaylists: () => {
        const release = workflowView.current?.release?.release;
        if (
          activeWorkflowOperation ||
          state.preparation.status !== "ready" ||
          !release?.Source.SelectedPlaylists?.length
        )
          return;
        dispatch({
          type: "playlist_reviewed",
          candidates: release.Source.SelectedPlaylists.map((candidate) => ({
            ...candidate,
            items: [...candidate.items],
          })),
        });
      },
      confirmPlaylists: (captureHDRMetadata = false) => {
        if (
          !state.playlist.required ||
          !playlistSelectionComplete(state.playlist.candidates, state.playlist.selected) ||
          activeWorkflowOperation
        ) {
          return Promise.resolve(false);
        }
        const intent = cloneIntent({
          ...state.preparationIntent,
          playlist: {
            Set: true,
            Selected: [...state.playlist.selected],
            UseAll: state.playlist.useAll,
          },
        });
        if (state.preparation.status === "ready") {
          return runPreparationFor("prepare", state.selectedSource, intent, {
            confirmBDMVRescan: false,
            captureHDRMetadata,
          });
        }
        if (!state.preparation.correlationID) return Promise.resolve(false);
        abortController("preparation");
        const controller = new AbortController();
        controllers.current.preparation = controller;
        resetCancellationFeedback(controller);
        const sourcePath = state.preparation.sourcePath;
        const commandRevision = state.commandRevision;
        const correlationID = state.preparation.correlationID;
        const operation = lastPreparation.current?.operation || "prepare";
        lastPreparation.current = { operation, sourcePath, intent, captureHDRMetadata };
        dispatch({
          type: "playlist_resumed",
          sourcePath,
          commandRevision,
          correlationID,
          intent,
        });
        return executePreparation(
          operation,
          sourcePath,
          intent,
          { confirmBDMVRescan: false, captureHDRMetadata },
          commandRevision,
          correlationID,
          controller,
          {
            inputEditRevision: state.inputEditRevision,
            correctionDirty: state.correctionDirty,
            resetFields: state.correctionResetFields.map((field) => ({ ...field })),
            confirmFields: state.correctionConfirmFields.map((field) => ({ ...field })),
            valueFields: state.correctionValueFields.map((field) => ({ ...field })),
            trackerInputAnswers: Object.fromEntries(
              Object.entries(state.trackerInputAnswers).map(([tracker, answers]) => [
                tracker,
                { ...answers },
              ]),
            ),
            selectedTrackers: [...state.selectedTrackers],
          },
        );
      },
      cancelPlaylistSelection: () => {
        abortController("preparation");
        dispatch({ type: "playlist_dismissed" });
      },
      cancelPreparation,
      prepareSource: (sourcePath, intent) => runPreparationFor("prepare", sourcePath, intent),
      openSource: (sourcePath) =>
        runPreparationFor("prepare", sourcePath, emptyPreparationIntent(), {
          confirmBDMVRescan: false,
          acceptPendingInput: true,
        }),
      recoverLegacyWorkflow,
      close: releaseActiveInput,
      resetSource: (sourcePath, intent) => runPreparationFor("reset", sourcePath, intent),
      prepare: () => runPreparation("prepare"),
      reset: () => runPreparation("reset"),
      confirmBDMVRescan: () => {
        const retry = lastPreparation.current;
        if (!retry || state.preparation.failure?.Recovery !== "confirm")
          return Promise.resolve(false);
        return runPreparationFor(retry.operation, retry.sourcePath, retry.intent, {
          confirmBDMVRescan: true,
          captureHDRMetadata: retry.captureHDRMetadata,
        });
      },
      selectCandidate: (releaseID) => runCandidateAction({ Mode: "manual", Release: releaseID }),
      cancelCandidateDetails,
      fetchCandidateDetails: (releaseID) =>
        runCandidateAction(
          undefined,
          releaseID ? { ReleaseID: releaseID, All: false } : { ReleaseID: "", All: true },
        ),
      setCandidateSelection: (mode) => runCandidateAction({ Mode: mode, Release: "" }),
    },
    duplicates: {
      view: {
        status:
          (duplicateStartPending &&
            !(questionnaireRefreshPending && duplicateOperation?.command === "project_trackers")) ||
          (workflowView.status === "running" && !questionnaireRefreshPending)
            ? "running"
            : duplicatesReady
              ? "ready"
              : workflowDupeAssessment?.status === "failed"
                ? "error"
                : "idle",
        assessment: duplicateAssessmentCurrent ? workflowDupeAssessment : null,
        projections: duplicateAssessmentCurrent ? workflowView.current?.projections || null : null,
        preflight: duplicateAssessmentCurrent ? workflowView.current?.preflight || null : null,
        completed:
          duplicateOperation?.completed ||
          workflowDupeAssessment?.results.filter((result) =>
            ["completed", "failed", "skipped"].includes(result.status),
          ).length ||
          0,
        total:
          duplicateOperation?.total ||
          workflowView.current?.projections?.projections.length ||
          state.selectedTrackers.length,
        selectedTrackers: state.selectedTrackers,
        releaseNameOverrides: state.releaseNameOverrides,
        questionnaires: questionnaireSnapshotCurrent ? questionnaires : [],
        preparationQuestionnaires: questionnaireSnapshotCurrent
          ? questionnaires.map((projection) => ({
              ...projection,
              questionnaire: projection.preparationQuestionnaire,
            }))
          : [],
        questionnaireStatus,
        questionnaireError: questionnaireRefreshCurrent ? questionnaireRefresh.error : "",
        questionnaireAnswers: state.questionnaireAnswers,
        questionnaireDirty,
        error: workflowView.failure?.Message || state.duplicatesError || "",
      },
      run: async () => {
        dispatch({ type: "job_command_started", kind: "duplicates" });
        if (!state.release || !access.duplicates.available || state.selectedTrackers.length === 0) {
          dispatch({
            type: "job_command_failed",
            kind: "duplicates",
            error:
              access.duplicates.reason || "Select at least one tracker to run duplicate checking.",
          });
          return false;
        }
        if (!workflowView.current) {
          dispatch({
            type: "job_command_failed",
            kind: "duplicates",
            error: "Release workflow duplicate checking is unavailable.",
          });
          return false;
        }
        const completed = await checkBackendDuplicates();
        if (!completed) {
          dispatch({
            type: "job_command_failed",
            kind: "duplicates",
            error: workflowView.failure?.Message || "Duplicate workflow did not complete.",
          });
        }
        return completed;
      },
      chooseTrackers: (trackers) => dispatch({ type: "trackers_chosen", trackers }),
      refreshQuestionnaires,
      answerQuestionnaire: (tracker, key, value) =>
        dispatch({ type: "questionnaire_answered", tracker, key, value }),
      applyQuestionnaireAnswers: async () => {
        if (!access.duplicates.available || !duplicateAssessmentCurrent) return false;
        return checkBackendDuplicates("trackers_assessed");
      },
      confirmReleaseName: (tracker, value) =>
        dispatch({ type: "release_name_confirmed", tracker, value }),
      acknowledgeReleaseName: async (tracker, acknowledged) => {
        const normalizedTracker = tracker.trim().toUpperCase();
        const current = workflowView.current;
        const projection = current?.projections?.projections.find(
          (candidate) => candidate.trackerId === normalizedTracker,
        );
        const action = [
          ...(current?.workflow.requiredActions || []),
          ...(projection?.requiredActions || []),
        ].find(
          (candidate) =>
            candidate.kind === "provide_tracker_input" &&
            candidate.trackerId === normalizedTracker &&
            candidate.status === (acknowledged ? "pending" : "resolved"),
        );
        const releaseName = (
          state.releaseNameOverrides[normalizedTracker] ??
          projection?.uploadReleaseName ??
          ""
        ).trim();
        if (!current || !projection || !action || (acknowledged && !releaseName)) return false;
        return runBackendWorkflow((latest, commandID, signal) =>
          continueBackendGoal(latest, "duplicates_decided", {}, commandID, signal, {
            answers: [
              {
                actionId: action.id,
                workflowRevision: latest.workflow.revision,
                ...(acknowledged ? { textValue: releaseName } : {}),
                confirmed: acknowledged,
              },
            ],
          }),
        );
      },
      acknowledgeRules: async (tracker, acknowledged) => {
        const normalizedTracker = tracker.trim().toUpperCase();
        const current = workflowView.current;
        const projection = current?.projections?.projections.find(
          (candidate) => candidate.trackerId === normalizedTracker,
        );
        const actions = acknowledged
          ? current?.workflow.requiredActions
          : projection?.requiredActions;
        const action = actions?.find(
          (candidate) =>
            candidate.kind === "authorize_rules" &&
            candidate.trackerId === normalizedTracker &&
            candidate.status === (acknowledged ? "pending" : "resolved"),
        );
        if (!current || !action) return false;
        return runBackendWorkflow((latest, commandID, signal) =>
          continueBackendGoal(latest, "duplicates_decided", {}, commandID, signal, {
            answers: [
              {
                actionId: action.id,
                workflowRevision: latest.workflow.revision,
                confirmed: acknowledged,
              },
            ],
          }),
        );
      },
      cancel: async () => {
        if (!workflowView.current) return false;
        return cancelBackendWorkflow();
      },
      setIgnored: (tracker, ignored) => {
        const normalizedTracker = tracker.trim().toUpperCase();
        const result = workflowDupeAssessment?.results.find(
          (candidate) => candidate.trackerId === normalizedTracker,
        );
        if (!result) return;
        const inClient = result.matches?.some(
          (match) => match.reason?.trim().toLowerCase() === "in_client",
        );
        const hasReviewableEvidence =
          Boolean(result.reviewReasons?.length) ||
          Boolean(result.matches?.length) ||
          (Boolean(result.search?.pages) && result.search?.complete === false);
        const canOverride =
          !inClient &&
          hasReviewableEvidence &&
          ["pending", "accepted", "ignored"].includes(result.decision);
        if (!canOverride) return;
        void runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            "duplicates_decided",
            {
              duplicateDecisions: {
                [normalizedTracker]: ignored ? "ignored" : "accepted",
              },
              staffTokenConfirmations:
                ignored &&
                current.projections?.executionMode !== "debug" &&
                result.requiresStaffToken &&
                workflowDupeAssessment
                  ? { [normalizedTracker]: workflowDupeAssessment.id }
                  : undefined,
            },
            commandID,
            signal,
          ),
        );
      },
    },
    hdrAnalysis: {
      view: {
        available: access.hdrAnalysis.available,
        status: hdrStatus,
        releaseGeneration: Number(preparedRelease?.Generation || 0),
        targets: workflowView.current?.release?.display.hdrTargets || [],
        result: retainedHDRAnalysis,
        pendingRequest: pendingHDRRequest,
        comparison: workflowView.current?.workflow.hdrComparison || null,
        requirementsNeedRefresh:
          access.hdrAnalysis.available &&
          state.selectedTrackers.length > 0 &&
          !duplicateAssessmentCurrent &&
          questionnaireStatus === "idle" &&
          workflowView.status !== "running" &&
          !activeWorkflowOperation,
        gradeComparisonTrackers,
        selectionRecoveryNote: workflowView.current?.workflow.hdrImages?.recoveryNote,
        includedArtifactIDs: workflowView.current?.workflow.hdrAnalysisEnabled
          ? workflowView.current.workflow.hdrImages?.artifactIds ||
            retainedHDRAnalysis?.targets.flatMap((target) =>
              (target.artifacts || [])
                .filter(
                  (artifact) =>
                    artifact.kind === "hdr10plus_plot" ||
                    artifact.kind === "dolby_vision_l1_plot" ||
                    ((artifact.kind === "audio_waveform" ||
                      artifact.kind === "audio_spectrogram") &&
                      target.decoded?.some(
                        (decoded) =>
                          decoded.mode === "audio" &&
                          decoded.measured > 0 &&
                          (decoded.state === "complete" || decoded.state === "inconclusive") &&
                          decoded.artifacts?.includes(artifact.id),
                      )),
                )
                .map((artifact) => artifact.id),
            ) ||
            []
          : [],
        phase: hdrOperation?.phase || "",
        message:
          currentHDRCancellation && !currentHDRCancellation.error
            ? "Cancellation requested."
            : hdrOperation?.message || "",
        progress: hdrOperation?.progress || 0,
        mutationBlockedReason: hdrMutationBlockedReason,
        error: hdrError || (questionnaireRefreshCurrent ? questionnaireRefresh.error : ""),
      },
      generate: runHDRAnalysis,
      refreshRequirements: refreshQuestionnaires,
      selectComparison: (sourcePath) =>
        runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.selectHDRComparison(current, sourcePath, commandID, signal),
        ),
      retryDecoded: (modes) =>
        !pendingHDRRequest && retainedHDRAnalysis?.decoded
          ? runHDRAnalysis({
              targetIDs: retainedHDRAnalysis.targetIds,
              peakSource: retainedHDRAnalysis.peakSource,
              formats: retainedHDRAnalysis.formats,
              profileVersion: retainedHDRAnalysis.profileVersion,
              decoded: retainedHDRAnalysis.decoded,
              decodedRetry: { analysisAttemptId: retainedHDRAnalysis.attemptId, modes: [...modes] },
            })
          : Promise.resolve(false),
      setIncludedArtifacts: (artifactIDs) =>
        runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.setHDRAnalysisEnabled(current, artifactIDs, commandID, signal),
        ),
      retry: () =>
        hdrRetryRequest
          ? runHDRAnalysis({
              targetIDs: hdrRetryRequest.targetIds,
              peakSource: hdrRetryRequest.peakSource,
              formats: hdrRetryRequest.formats || undefined,
              profileVersion: hdrRetryRequest.profileVersion,
              decoded: hdrRetryRequest.decoded || undefined,
              decodedRetry: pendingHDRRequest?.decodedRetry || undefined,
            })
          : Promise.resolve(false),
      cancel: cancelHDRAnalysis,
      artifactURL: (id) =>
        workflowView.current && retainedHDRAnalysis
          ? activePorts.workflow.hdrAnalysisURL(
              workflowView.current,
              retainedHDRAnalysis.id,
              retainedHDRAnalysis.revision,
              id,
            )
          : "",
    },
    audioAnalysis: {
      view: {
        available: access.audioAnalysis.available,
        enabled: workflowView.current?.workflow.audioAnalysisEnabled === true,
        status: audioAnalysisStatus,
        releaseGeneration: Number(preparedRelease?.Generation || 0),
        sourceLabel:
          workflowView.current?.release?.display.ReleaseName ||
          preparedRelease?.Naming.ReleaseName ||
          "Prepared source",
        sourceContext: [
          preparedRelease?.Source.Classification?.DiscType,
          preparedRelease?.Source.Classification?.Container,
        ]
          .filter(Boolean)
          .join(" · "),
        primaryTrackID: preparedRelease?.Media?.PrimaryAudioTrackID || "",
        tracks: preparedAudioTracks as readonly MediaTrackFacts[],
        result: retainedAudioAnalysis,
        completed: audioOperation?.completed || 0,
        total: audioOperation?.total || retainedAudioAnalysis?.tracks.length || 0,
        operationItems: audioOperation?.items || [],
        mutationBlockedReason: audioMutationBlockedReason,
        error: currentAudioError,
      },
      generate: runAudioAnalysis,
      retry: () => {
        if (!retainedAudioAnalysis) return Promise.resolve(false);
        return runAudioAnalysis({
          resourceID: retainedAudioAnalysis.resourceId,
          selection: retainedAudioAnalysis.selection,
          trackIDs: retainedAudioAnalysis.trackIds,
          variants: retainedAudioAnalysis.variants,
          resourceLimits: retainedAudioAnalysis.resourceLimits,
        });
      },
      cancel: cancelAudioAnalysis,
      disable: disableAudioAnalysis,
      artifactURL: (artifactID) =>
        workflowView.current && retainedAudioAnalysis
          ? activePorts.workflow.audioAnalysisURL(
              workflowView.current,
              retainedAudioAnalysis.id,
              retainedAudioAnalysis.revision,
              artifactID,
            )
          : "",
    },
    screenshots: {
      comparisons: {
        view: {
          workflowID: workflowView.current?.workflow.id || "",
          restorePending: workflowView.current?.continuation.comparisonRestorePending,
          mainSourceCapabilities:
            workflowView.current?.release?.display.comparisonSourceCapabilities ?? undefined,
          plan: workflowView.current?.media?.comparisons || null,
          artifacts: workflowView.current?.media
            ? {
                ...workflowView.current.media,
                artifacts: workflowView.current.media.artifacts.map((artifact) => ({
                  ...artifact,
                  url:
                    artifact.kind === "hosted_image" ? artifact.url : workflowMediaURL(artifact.id),
                })),
              }
            : null,
          previews: Object.fromEntries(
            currentComparisonPreviews
              .filter(
                ({ source, retained }) =>
                  !retained.expired &&
                  (!retained.preview.observedIdentity ||
                    (retained.preview.workflowRevision ===
                      workflowView.current?.workflow.revision &&
                      retained.preview.media?.id === workflowView.current?.media?.id &&
                      retained.preview.media?.revision === workflowView.current?.media?.revision &&
                      Number.isFinite(Date.parse(retained.preview.expiresAt)))) &&
                  comparisonPreviewRendering(source, workflowView.current?.media?.comparisons) ===
                    retained.rendering,
              )
              .map(({ sourceID, retained }) => [sourceID, retained.preview]),
          ),
          previewPositions: Object.fromEntries(
            currentComparisonPreviews.map(({ sourceID, retained }) => [
              sourceID,
              retained.preview.timestampSeconds,
            ]),
          ),
          busy: screenshotStatus === "running" || workflowView.status === "running",
          blockedReason: screenshotMutationBlockedReason || access.screenshots.reason,
          error: screenshotError,
        },
        edit: editComparisons,
        discover: discoverComparisonSource,
        preview: previewComparisonFrame,
        importImages: (files, plan, replacement) =>
          runBackendWorkflow(
            async (initial, commandID, signal, updateAuthority) => {
              const current = await comparisonContext(initial, commandID, signal);
              updateAuthority(current);
              const resources: WorkflowResourceRef[] = [];
              for (const file of files) {
                resources.push(await activePorts.workflow.stageMedia(current, file, signal));
                if (cancellation.current?.controller.signal === signal)
                  await awaitWorkflowCommand(current, signal);
              }
              const edited =
                replacement && resources[0]
                  ? {
                      ...plan,
                      rows: plan.rows.map((row) =>
                        row.id === replacement.rowID
                          ? {
                              ...row,
                              cells: [
                                ...row.cells.filter((cell) =>
                                  replacement.artifactID
                                    ? cell.artifactId !== replacement.artifactID
                                    : cell.sourceId !== replacement.sourceID ||
                                      Boolean(cell.artifactId),
                                ),
                                { sourceId: replacement.sourceID, artifactId: resources[0]!.id },
                              ],
                            }
                          : row,
                      ),
                    }
                  : plan;
              return activePorts.workflow.editComparisons(
                current,
                {
                  action: "configure",
                  plan: edited,
                  attachments: resources.map((resource, order) => ({
                    resource,
                    kind: "comparison",
                    purpose: "comparison",
                    order,
                  })),
                },
                commandID,
                signal,
              );
            },
            screenshotCommandCallbacks(false, "comparison"),
          ),
      },
      view: {
        revision: state.screenshots.revision,
        status: screenshotStatus,
        activeAction:
          screenshotStatus === "running"
            ? currentScreenshotCommand?.action || screenshotLocalAction
            : null,
        plan: workflowView.current?.continuation.comparisonRestorePending
          ? null
          : state.screenshots.value,
        artifacts: workflowView.current?.media
          ? {
              ...workflowView.current.media,
              artifacts: workflowView.current.media.artifacts.map((artifact) => ({
                ...artifact,
                url:
                  artifact.kind === "hosted_image" ? artifact.url : workflowMediaURL(artifact.id),
              })),
            }
          : null,
        workflowMode: Boolean(workflowView.current),
        autoLoadPlan:
          ordinaryMediaGoal?.available === true &&
          (requirements.needsImages ||
            Boolean(workflowView.current?.continuation.comparisonRestorePending)),
        selections: state.screenshots.selections,
        finalSelectionArtifactIDs: selectedScreenshotIDs,
        previewImage: state.screenshots.previewImage,
        previewProcessing: state.screenshots.previewProcessing,
        previewTimestampSeconds: state.screenshots.previewTimestampSeconds,
        staleReason: state.screenshots.staleReason,
        mutationBlockedReason: screenshotMutationBlockedReason || ordinaryMediaReason,
        error: screenshotError,
      },
      load: loadScreenshotPlan,
      changeSelection: (index, value) =>
        dispatch({ type: "screenshot_selection_changed", index, value }),
      generate: generateScreenshots,
      previewFrame: previewWorkflowFrame,
      remove: (artifactID) => removeMediaArtifacts([artifactID], screenshotCommandCallbacks()),
      removeMany: (artifactIDs) => removeMediaArtifacts(artifactIDs, screenshotCommandCallbacks()),
      selectFinal: (artifactID, selected) => {
        if (!workflowView.current?.media) return Promise.resolve(false);
        return runBackendWorkflow(
          (current, commandID, signal) =>
            activePorts.workflow.setMediaSelection(
              current,
              [artifactID],
              selected,
              commandID,
              signal,
            ),
          screenshotCommandCallbacks(),
        );
      },
      reorderFinal: (fromIndex, toIndex) => {
        const artifactIDs = [...selectedScreenshotIDs];
        if (
          fromIndex === toIndex ||
          fromIndex < 0 ||
          toIndex < 0 ||
          fromIndex >= artifactIDs.length ||
          toIndex >= artifactIDs.length
        ) {
          return Promise.resolve(false);
        }
        const [moved] = artifactIDs.splice(fromIndex, 1);
        artifactIDs.splice(toIndex, 0, moved);
        return persistFinalScreenshotArtifacts(artifactIDs);
      },
      saveFinal: () => persistFinalScreenshotArtifacts(selectedScreenshotIDs),
      selectArtifact: (artifactID, selected) => {
        if (!workflowView.current) return Promise.resolve(false);
        return runBackendWorkflow(
          (current, commandID, signal) =>
            activePorts.workflow.setMediaSelection(
              current,
              [artifactID],
              selected,
              commandID,
              signal,
            ),
          screenshotCommandCallbacks(),
        );
      },
      deleteArtifacts: (artifactIDs) => {
        if (!workflowView.current) return Promise.resolve(false);
        return runBackendWorkflow(
          (current, commandID, signal) =>
            activePorts.workflow.deleteMedia(current, artifactIDs, commandID, signal),
          screenshotCommandCallbacks(),
        );
      },
      readImage: async (artifactID) => workflowMediaURL(artifactID),
    },
    menuImages: {
      view: {
        revision: state.menuImages.revision,
        status: state.menuImages.status,
        images: workflowMenuImages,
        artifacts: workflowView.current?.media || null,
        staleReason: "",
        error: workflowView.failure?.Message || state.menuImages.error,
      },
      load: () => loadMenuImages(),
      importFiles: (files) =>
        runBackendWorkflow(async (current, commandID, signal) => {
          const resources = [];
          for (const file of files) {
            resources.push(await activePorts.workflow.stageMedia(current, file, signal));
            if (cancellation.current?.controller.signal === signal) {
              await awaitWorkflowCommand(current, signal);
            }
          }
          return activePorts.workflow.attachMedia(current, resources, commandID, signal);
        }),
      capture: () =>
        runBackendWorkflow((current, commandID, signal) =>
          continueBackendGoal(
            current,
            "media_ready",
            {
              media: {
                screenshotCount: 0,
                purpose: "menu",
                captureDvdMenus: true,
                maxDvdMenuItems: 0,
              },
            },
            commandID,
            signal,
          ),
        ),
      cancelCapture: () => {
        void cancelBackendWorkflow();
      },
      remove: (artifactID) => removeMediaArtifacts([artifactID]),
    },
    uploadedImages: {
      view: {
        revision: state.uploadedImages.revision,
        status: workflowView.status === "running" ? "running" : state.uploadedImages.status,
        candidates: workflowUploadCandidates,
        uploaded: workflowUploadedImages,
        selectedArtifactIDs: state.uploadedImages.selectedArtifactIDs,
        failures: workflowHostFailures,
        progress: state.uploadedImages.progress,
        staleReason: state.uploadedImages.staleReason,
        error: workflowView.failure?.Message || workflowView.error || state.uploadedImages.error,
      },
      load: () => loadUploadedImages(),
      select: (artifactID, selected) =>
        dispatch({ type: "upload_image_selected", artifactID, selected }),
      selectAll: (selected) => dispatch({ type: "upload_images_selected_all", selected }),
      upload: () => {
        const candidates = new Set(workflowUploadCandidates.map((item) => item.image.artifactID));
        const artifactIDs = state.uploadedImages.selectedArtifactIDs.filter((id) =>
          candidates.has(id),
        );
        return runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.uploadImages(current, artifactIDs, commandID, signal),
        );
      },
      remove: (artifactID, _host) =>
        runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.removeHostedImages(current, [artifactID], commandID, signal),
        ),
    },
    descriptions: {
      view: {
        revision: state.descriptions.revision,
        status: workflowView.status,
        artifact: workflowView.current?.descriptions || null,
        rawByGroup: state.descriptions.rawByGroup,
        renderedByGroup: state.descriptions.renderedByGroup,
        dirtyGroups: state.descriptions.dirtyGroups,
        staleReason: state.descriptions.staleReason,
        notice: state.descriptions.notice,
        error: workflowView.failure?.Message || state.descriptions.error,
      },
      load: loadDescriptions,
      edit: (groupKey, raw) => dispatch({ type: "description_edited", groupKey, raw }),
      render: renderDescription,
      save: (groupKey) => saveDescription(groupKey, false),
      reset: (groupKey) => saveDescription(groupKey, true),
    },
    upload: {
      view: {
        revision: workflowView.current?.workflow.revision ?? 0,
        selectedTrackers: state.selectedTrackers,
        projections: workflowView.current?.projections || null,
        questionnaireDirty,
        workflowBusy: Boolean(controllers.current.workflow),
        options: uploadOptions,
        liveTest,
        mutationsAllowed: mutationsAllowed && state.activeInput.state !== "recovering",
        dryRunStatus: workflowDryRunStatus,
        uploadStatus: workflowUploadStatus,
        dryRunResult: workflowView.current?.dryRun || null,
        result: workflowView.current?.uploadResult || null,
        trackerOutcomes: workflowView.current?.continuation?.trackerOutcomes || [],
        submissionExclusions: workflowView.current?.workflow.submissionExclusions || [],
        error: workflowView.failure?.Message || workflowView.error || state.uploadError || "",
      },
      chooseTrackers: (trackers) => dispatch({ type: "trackers_chosen", trackers }),
      changeOptions: (options: Partial<UploadRunOptions>) =>
        dispatch({
          type: "upload_options_changed",
          value: liveTest ? { ...options, noSeed: true } : options,
        }),
      runDryRun,
      start: async () => {
        if (!mutationsAllowed) return false;
        dispatch({ type: "job_command_started", kind: "upload" });
        if (!workflowView.current) {
          dispatch({
            type: "job_command_failed",
            kind: "upload",
            error: "Prepare the release workflow first.",
          });
          return false;
        }
        const completed = await executeExactUpload();
        if (!completed) {
          dispatch({
            type: "job_command_failed",
            kind: "upload",
            error: workflowView.failure?.Message || "Upload execution failed.",
          });
        }
        return completed;
      },
      cancel: async () => {
        if (!workflowView.current) return false;
        return cancelBackendWorkflow();
      },
      retry: async () => {
        if (!mutationsAllowed || questionnaireDirty) return false;
        const result = workflowView.current?.uploadResult;
        const trackerIDs = (result?.results || [])
          .filter(canRetrySubmission)
          .map((item) => item.trackerId);
        if (!result || trackerIDs.length === 0) return false;
        return runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.retryFailedUploads(
            current,
            { id: result.id, revision: result.revision },
            trackerIDs,
            state.uploadOptions.noSeed,
            commandID,
            signal,
          ),
        );
      },
      retryClientInjection: async () => {
        if (!mutationsAllowed) return false;
        const result = workflowView.current?.uploadResult;
        const trackerIDs = (result?.results || [])
          .filter(canRetryClientInjection)
          .map((item) => item.trackerId);
        if (!result || trackerIDs.length === 0) return false;
        return runBackendWorkflow((current, commandID, signal) =>
          activePorts.workflow.retryClientInjections(
            current,
            { id: result.id, revision: result.revision },
            trackerIDs,
            commandID,
            signal,
          ),
        );
      },
    },
  };

  return <SessionContext.Provider value={session}>{children}</SessionContext.Provider>;
}

/** Returns the sole active-release workflow interface. */
export const useReleaseSession = (): ReleaseSession => {
  const session = useContext(SessionContext);
  if (!session) throw new Error("ReleaseSessionProvider is required");
  return session;
};

export type { ReleaseSessionPorts } from "./ports";
export type { ReleaseSession } from "./types";
export { routeAccess } from "./navigation";
