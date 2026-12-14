// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

type Category string

const (
	CategoryUnknown Category = ""
	CategoryMovie   Category = "MOVIE"
	CategoryTV      Category = "TV"
)

func NormalizeCategory(value string) Category {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return CategoryUnknown
	}

	upper := strings.ToUpper(trimmed)
	switch upper {
	case string(CategoryMovie), "FILM":
		return CategoryMovie
	case string(CategoryTV), "SHOW", "SERIES", "TVSHOW", "TV-SHOW", "EPISODE":
		return CategoryTV
	}
	if strings.Contains(upper, "MOVIE") {
		return CategoryMovie
	}
	if strings.Contains(upper, "TV") || strings.Contains(upper, "SERIES") || strings.Contains(upper, "EPISODE") {
		return CategoryTV
	}
	return Category(trimmed)
}

func (c Category) Canonical() Category {
	return NormalizeCategory(string(c))
}

func (c Category) IsValid() bool {
	switch c.Canonical() {
	case CategoryMovie, CategoryTV:
		return true
	case CategoryUnknown:
		return false
	default:
		return false
	}
}

func (c Category) Value() (driver.Value, error) {
	canonical := c.Canonical()
	switch canonical {
	case CategoryMovie, CategoryTV:
		return string(canonical), nil
	case CategoryUnknown:
		return strings.TrimSpace(string(c)), nil
	default:
		return strings.TrimSpace(string(c)), nil
	}
}

func (c *Category) Scan(src any) error {
	if c == nil {
		return errors.New("api: scan category: nil destination")
	}
	if src == nil {
		*c = CategoryUnknown
		return nil
	}

	switch value := src.(type) {
	case string:
		*c = Category(strings.TrimSpace(value))
		return nil
	case []byte:
		*c = Category(strings.TrimSpace(string(value)))
		return nil
	default:
		return fmt.Errorf("api: scan category: unsupported type %T", src)
	}
}

type FileMetadata struct {
	Path       string
	InfoHash   string
	UpdatedAt  time.Time `ts_type:"string"`
	DiscType   string
	VideoPath  string
	FileList   []string
	SourceSize int64
	Scene      bool
	SceneName  string
	SceneIMDB  int
	// Category is the normalized movie/TV content category that drives upload
	// logic. It is seeded from release parsing but should be overridden by a
	// supported TrackerMetadata.Category when that value is available, since a
	// site-reported movie/TV category is the authoritative classification for
	// the upload.
	Category   Category
	Type       string
	Artist     string
	Title      string
	Subtitle   string
	Alt        string
	Year       int
	Month      int
	Day        int
	Source     string
	Resolution string
	Codec      []string
	Audio      []string
	HDR        []string
	Ext        string
	Language   []string
	Site       string
	Genre      string
	Channels   string
	Collection string
	Region     string
	Size       string
	Group      string
	Disc       string
	Cut        []string
	Edition    []string
	Other      []string
}

type TrackerMetadata struct {
	// ImportedScreenshotEvidence is collection-only. Source-cache persistence
	// must not retain it; canonical preparation captures the selected receipt.
	ImportedScreenshotEvidence *ImportedScreenshotEvidence `json:"-"`
	SourcePath                 string
	Tracker                    string
	TrackerID                  string
	TorrentURL                 string
	InfoHash                   string
	TMDBID                     int
	IMDBID                     int
	TVDBID                     int
	MALID                      int
	// Category is site-reported movie/TV evidence consumed only by canonical
	// external-identity resolution; unsupported values are ignored.
	Category      Category
	Description   string
	ImageURLs     []string
	ImagePreviews map[string]string
	Filename      string
	Matched       bool
	UpdatedAt     time.Time `ts_type:"string"`
}

type TrackerTimestamp struct {
	Tracker   string
	UpdatedAt time.Time `ts_type:"string"`
}

type UploadRecord struct {
	Tracker    string
	Status     string
	CreatedAt  time.Time `ts_type:"string"`
	SourcePath string
}

type TrackerRuleFailure struct {
	SourcePath string
	Tracker    string
	Rule       string
	Reason     string
	// Disposition is normalized from legacy severity values during migration/readback.
	Disposition RuleDisposition
	// Authorized records whether the exact waivable result was accepted for the stored operation.
	Authorized bool
	CreatedAt  time.Time `ts_type:"string"`
}

type DescriptionOverride struct {
	SourcePath  string
	GroupKey    string
	Description string
	UpdatedAt   time.Time `ts_type:"string"`
}

type PlaylistSelection struct {
	SourcePath        string
	SourceFingerprint string
	SelectedPlaylists []string
	UseAll            bool
	UpdatedAt         time.Time `ts_type:"string"`
}

type Screenshot struct {
	Processing *ScreenshotProcessing `json:",omitempty"`
	// Tonemapping records actual processing; empty means unknown. ContentSHA256 binds it to image bytes.
	Tonemapping              ScreenshotTonemapping `json:",omitempty"`
	ContentSHA256            string                `json:",omitempty"`
	SourcePath               string
	PreparedMediaFingerprint string
	PreparedGeneration       PreparedGeneration
	DiscID                   string
	ImagePath                string
	Timestamp                float64
	FrameNumber              int
	Width                    int
	Height                   int
	Purpose                  ScreenshotPurpose
	CapturedAt               time.Time `ts_type:"string"`
}

// DiscMenuDeleteResult describes local references removed by one atomic menu
// deletion and retains the records needed for transactional compensation.
type DiscMenuDeleteResult struct {
	// Selection is the deleted manual or automatic menu selection.
	Selection ScreenshotFinalSelection
	// Screenshot is the deleted local screenshot record when one existed.
	Screenshot *Screenshot
	// UploadedImages are deleted local upload records. Remote assets are unchanged.
	UploadedImages []UploadedImageLink
	// ScreenshotSlots are deleted slot records whose selected image was removed.
	ScreenshotSlots []ScreenshotSlot
	// ScreenshotSlotVariants are variants deleted with a slot or because they
	// referenced the removed image.
	ScreenshotSlotVariants []ScreenshotSlotVariant
	// UploadedLinks counts local upload records removed with the selection.
	UploadedLinks int
}

// ScreenshotLifecycleRepository owns category-aware screenshot mutations that
// must stay atomic without expanding the general metadata repository contract.
type ScreenshotLifecycleRepository interface {
	// ReplaceNormalFinalSelections replaces non-menu selections while preserving disc menus.
	ReplaceNormalFinalSelections(ctx context.Context, binding PreparedMediaBinding, selections []ScreenshotFinalSelection) error
	// AppendManualMenuScreenshots atomically appends manual menu records and selections.
	AppendManualMenuScreenshots(ctx context.Context, binding PreparedMediaBinding, screenshots []Screenshot, selections []ScreenshotFinalSelection) error
	// ReplaceDVDMenuScreenshots atomically replaces automatic captures and returns their old local paths.
	ReplaceDVDMenuScreenshots(
		ctx context.Context,
		binding PreparedMediaBinding,
		screenshots []Screenshot,
		selections []ScreenshotFinalSelection,
	) ([]string, error)
	// DeleteDiscMenuScreenshot atomically removes one manual or automatic menu
	// selection and returns the local records needed to compensate the deletion.
	DeleteDiscMenuScreenshot(ctx context.Context, binding PreparedMediaBinding, imagePath string) (DiscMenuDeleteResult, error)
	// RestoreDiscMenuScreenshot atomically restores a result returned by
	// DeleteDiscMenuScreenshot for the same exact prepared-media binding.
	RestoreDiscMenuScreenshot(ctx context.Context, binding PreparedMediaBinding, deleted DiscMenuDeleteResult) error
}

type DVDMediaInfo struct {
	SourcePath      string
	IFOPath         string
	VOBPath         string
	VOBSet          string
	Width           int
	Height          int
	FrameRate       string
	ScanType        string
	Resolution      string
	HighFrameRate   bool
	MediaInfoJSON   string
	MediaInfoText   string
	VOBMediaInfoRaw string
	UpdatedAt       time.Time `ts_type:"string"`
}

// ReleaseStateRepository persists the state used to prepare one release.
// Implementations preserve path validation, UTC timestamps, and ErrNotFound
// identity for missing optional records.
type ReleaseStateRepository interface {
	GetByPath(ctx context.Context, path string) (FileMetadata, error)
	Save(ctx context.Context, metadata FileMetadata) error
	GetExternalIdentity(ctx context.Context, path string) (ExternalIdentity, error)
	SaveExternalIdentity(ctx context.Context, ids ExternalIdentity) error
	GetExternalMetadata(ctx context.Context, path string) (SourceScopedMetadata, error)
	SaveExternalMetadata(ctx context.Context, metadata SourceScopedMetadata) error
	SaveDVDMediaInfo(ctx context.Context, info DVDMediaInfo) error
	GetReleaseNameOverrides(ctx context.Context, path string) (ReleaseNameOverrides, error)
	SaveReleaseNameOverrides(ctx context.Context, path string, overrides ReleaseNameOverrides) error
}

// PreparedReleaseRepository owns whole-generation prepared facts. Commits and
// purges include canonical identity and source-scoped provider metadata in one
// transaction.
type PreparedReleaseRepository interface {
	LoadPreparedRelease(ctx context.Context, sourcePath string) (PreparedRelease, error)
	CommitPreparedRelease(ctx context.Context, release PreparedRelease) error
	PurgePreparedRelease(ctx context.Context, sourcePath string) error
	LoadReleaseCorrections(context.Context, string) (ReleaseCorrectionsSnapshot, error)
	UpdateReleaseCorrections(context.Context, string, ReleaseCorrectionUpdate) (ReleaseCorrectionsSnapshot, error)
	CompareAndSwapReleaseCorrections(context.Context, string, uint64, StoredReleaseCorrectionsV1) (ReleaseCorrectionsSnapshot, error)
	// CommitPreparedReleaseWithCorrections computes compatibility from the authoritative
	// correction revision inside the generation transaction. The callback must perform
	// only local computation; its error rolls back both corrections and generation.
	// A non-nil predecessor generation must still be current before any write.
	CommitPreparedReleaseWithCorrections(context.Context, PreparedRelease, *PreparedGeneration, uint64, StoredReleaseCorrectionsV1,
		func(uint64) (PreparationCompatibility, error)) (uint64, error)
}

// ReleaseSelectionRepository persists user-selected description and playlist
// state. Explicit empty selections are distinct from missing records.
type ReleaseSelectionRepository interface {
	GetDescriptionOverride(ctx context.Context, path string, groupKey string) (DescriptionOverride, error)
	ListDescriptionOverridesByPath(ctx context.Context, path string) ([]DescriptionOverride, error)
	SaveDescriptionOverride(ctx context.Context, override DescriptionOverride) error
	DeleteDescriptionOverride(ctx context.Context, path string, groupKey string) error
	GetPlaylistSelection(ctx context.Context, sourcePath string) (PlaylistSelection, error)
	SavePlaylistSelection(ctx context.Context, sourcePath string, sourceFingerprint string, playlists []string, useAll bool) error
}

// WorkflowScope identifies one owner-scoped retained workflow.
type WorkflowScope struct {
	OwnerID    string
	WorkflowID WorkflowID
}

// HistoryCleanupSnapshot contains persisted local paths and private workflow
// scopes needed by Core's cleanup policy. Its slices are caller-owned.
type HistoryCleanupSnapshot struct {
	Metadata       *FileMetadata
	ArtifactPaths  []string
	WorkflowScopes []WorkflowScope
}

// HistoryRepository owns persisted history projection, cleanup discovery, and
// atomic release-state purge. Filesystem deletion remains outside this seam.
type HistoryRepository interface {
	ListHistoryEntries(ctx context.Context) ([]HistoryEntry, error)
	LoadHistoryRecord(ctx context.Context, sourcePath string) (HistoryRecord, error)
	LoadHistoryCleanupSnapshot(ctx context.Context, sourcePath string) (HistoryCleanupSnapshot, error)
	// WithHistoryDeletion serializes guarded history cleanup with repository
	// deletion. The callback context carries the transaction-scoped repository.
	WithHistoryDeletion(context.Context, func(context.Context) error) error
	ListHistoryProtectedSourcePaths(ctx context.Context) ([]string, error)
	ListStoredHistoryArtifactPaths(ctx context.Context) ([]string, error)
	ListStoredReleasePaths(ctx context.Context) ([]string, error)
	PurgeContentData(ctx context.Context, path string) error
}

// UploadLedgerRepository owns upload-attempt creation, latest-record status
// transitions, and canonical newest-first history queries.
type UploadLedgerRepository interface {
	ListUploadHistoryByPath(ctx context.Context, sourcePath string) ([]UploadRecord, error)
	CreateUploadRecord(ctx context.Context, record UploadRecord) error
	UpdateLatestUploadRecordStatus(ctx context.Context, sourcePath string, tracker string, status string) error
}

// TrackerStateRepository persists tracker-derived metadata, refresh times, and
// atomic replacement of rule-failure sets.
type TrackerStateRepository interface {
	SaveTrackerRuleFailures(ctx context.Context, sourcePath string, tracker string, failures []TrackerRuleFailure) error
	ListTrackerRuleFailuresByPath(ctx context.Context, path string) ([]TrackerRuleFailure, error)
	GetTrackerTimestamp(ctx context.Context, tracker string) (time.Time, error)
	SaveTrackerTimestamp(ctx context.Context, timestamp TrackerTimestamp) error
	SaveTrackerMetadata(ctx context.Context, metadata TrackerMetadata) error
	ListTrackerMetadataByPath(ctx context.Context, path string) ([]TrackerMetadata, error)
}

// MediaAssetSnapshot is a coherent caller-owned view of persisted media
// records for one release. Returned slices and nested variant slices may be
// mutated by callers without changing repository state.
type MediaAssetSnapshot struct {
	Screenshots     []Screenshot
	FinalSelections []ScreenshotFinalSelection
	ScreenshotSlots []ScreenshotSlot
	UploadedImages  []UploadedImageLink
}

// MediaAssetRepository persists screenshot, selection, slot, variant, and
// uploaded-image records. Screenshot lifecycle mutations are atomic.
type MediaAssetRepository interface {
	// CloneAudioAnalysisUploads copies hosted links for integrity-verified audio clones within one source; callers verify compatibility and pass exact artifact paths.
	CloneAudioAnalysisUploads(ctx context.Context, prior ReleaseRef, binding PreparedMediaBinding, paths map[string]string) error
	// CloneHDRAnalysisUploads copies only HDR hosted provenance to integrity-verified PNG clones.
	CloneHDRAnalysisUploads(ctx context.Context, prior ReleaseRef, binding PreparedMediaBinding, paths map[string]string) error
	ScreenshotLifecycleRepository
	LoadMediaAssetSnapshot(ctx context.Context, binding PreparedMediaBinding) (MediaAssetSnapshot, error)
	SaveScreenshot(ctx context.Context, binding PreparedMediaBinding, screenshot Screenshot) error
	ListScreenshotsByPath(ctx context.Context, binding PreparedMediaBinding) ([]Screenshot, error)
	DeleteScreenshot(ctx context.Context, binding PreparedMediaBinding, imagePath string) error
	SaveFinalSelections(ctx context.Context, binding PreparedMediaBinding, selections []ScreenshotFinalSelection) error
	ListFinalSelections(ctx context.Context, binding PreparedMediaBinding) ([]ScreenshotFinalSelection, error)
	DeleteFinalSelection(ctx context.Context, binding PreparedMediaBinding, imagePath string) error
	ReplaceScreenshotSlots(ctx context.Context, binding PreparedMediaBinding, slots []ScreenshotSlot) error
	ListScreenshotSlotsByPath(ctx context.Context, binding PreparedMediaBinding) ([]ScreenshotSlot, error)
	UpsertScreenshotSlotVariants(ctx context.Context, binding PreparedMediaBinding, variants []ScreenshotSlotVariant) error
	SaveUploadedImages(ctx context.Context, binding PreparedMediaBinding, host string, images []UploadedImageLink) error
	ListUploadedImagesByPath(ctx context.Context, binding PreparedMediaBinding) ([]UploadedImageLink, error)
	DeleteUploadedImage(ctx context.Context, binding PreparedMediaBinding, imagePath string, host string) error
}

// ReleaseWorkflowStateRecord is one owner-scoped durable public workflow
// state. Payload is application-owned safe JSON; repository adapters must not
// interpret or augment it with credentials or process-local authority.
type ReleaseWorkflowStateRecord struct {
	OwnerID             string
	WorkflowID          WorkflowID
	Revision            WorkflowRevision
	Status              WorkflowStatus
	CreationKey         string
	CreationFingerprint WorkflowFingerprint
	Payload             []byte
	CreatedAt           time.Time
	UpdatedAt           time.Time
	// DescriptionReuse is a pending cache write coupled to a successful state
	// update. It is intentionally excluded from transport and state payload JSON.
	DescriptionReuse *ReusableDescriptionRecord `json:"-"`
	// EffectResolution commits a verified non-completion and its workflow
	// checkpoint together. It is not part of transport or state payload JSON.
	EffectResolution *ReleaseWorkflowEffectResolution `json:"-"`
}

// ReleaseWorkflowEffectResolution identifies the latest effect whose verified
// non-completion accompanies a workflow save. Started or succeeded effects reject
// the entire save, preserving their outcome and submission fence. Tracker
// submissions also require exact attempt identity and no retained acceptance.
type ReleaseWorkflowEffectResolution struct {
	Kind    WorkflowExternalEffectKind
	ScopeID string
	// Expected binds reconciliation to one operation/effect pair. It is required
	// for tracker submissions and may be omitted for older non-submission actions.
	Expected []WorkflowExternalEffectReceipt
}

// ReleaseWorkflowStateRepository persists safe public workflow state with
// owner scoping, durable create idempotency, and optimistic revision updates.
type ReleaseWorkflowStateRepository interface {
	CreateReleaseWorkflowState(context.Context, ReleaseWorkflowStateRecord) (ReleaseWorkflowStateRecord, bool, error)
	LoadReleaseWorkflowState(context.Context, string, WorkflowID) (ReleaseWorkflowStateRecord, error)
	SaveReleaseWorkflowState(context.Context, WorkflowRevision, ReleaseWorkflowStateRecord) error
	CheckpointReleaseWorkflowResources(context.Context, ReleaseWorkflowStateRecord) error
	DeleteReleaseWorkflowState(context.Context, string, WorkflowID) error
	DeleteTerminalReleaseWorkflowStatesBefore(context.Context, time.Time) (int64, error)
}

// ReleaseWorkflowOperationRecord binds durable pollable progress to one exact
// accepted workflow command without embedding progress in aggregate state.
type ReleaseWorkflowOperationRecord struct {
	OwnerID            string
	WorkflowID         WorkflowID
	OperationID        WorkflowOperationID
	ExpectedRevision   WorkflowRevision
	IdempotencyKey     string
	CommandFingerprint WorkflowFingerprint
	ProcessEpoch       string
	Status             WorkflowOperationStatus
	// HDRCleanupRelease binds unfinished HDR files to this operation's exact prepared generation.
	// The zero value represents no HDR allocation; this authority is private to the repository.
	HDRCleanupRelease ReleaseRef
}

// ReleaseWorkflowOperationRepository persists operation lifecycle and progress
// independently from workflow aggregate revisions.
type ReleaseWorkflowOperationRepository interface {
	CreateReleaseWorkflowOperation(context.Context, ReleaseWorkflowOperationRecord) (ReleaseWorkflowOperationRecord, bool, error)
	LoadReleaseWorkflowOperation(context.Context, string, WorkflowID, WorkflowOperationID) (ReleaseWorkflowOperationRecord, error)
	LoadReleaseWorkflowOperationByIdempotency(
		context.Context,
		string,
		WorkflowID,
		string,
		string,
	) (ReleaseWorkflowOperationRecord, error)
	LoadLatestReleaseWorkflowOperation(context.Context, string, WorkflowID) (ReleaseWorkflowOperationRecord, error)
	SaveReleaseWorkflowOperation(context.Context, uint64, ReleaseWorkflowOperationRecord) error
	ListActiveReleaseWorkflowOperations(context.Context) ([]ReleaseWorkflowOperationRecord, error)
	// ListInterruptedReleaseWorkflowOperationsWithIncompleteWork returns interrupted
	// operations with an existing unfinished work row for one owner and workflow.
	ListInterruptedReleaseWorkflowOperationsWithIncompleteWork(context.Context, string, WorkflowID) ([]ReleaseWorkflowOperationRecord, error)
	DeleteTerminalReleaseWorkflowOperationsBefore(context.Context, time.Time) (int64, error)
}

// ReleaseWorkflowIntentRecord is one accepted Continue request. IntentPayload
// contains the exact application-owned request JSON and must never contain
// process-local execution authority.
type ReleaseWorkflowIntentRecord struct {
	OwnerID            string
	WorkflowID         WorkflowID
	IdempotencyKey     string
	RequestFingerprint WorkflowFingerprint
	Goal               WorkflowGoal
	IntentPayload      []byte
	AcceptedAt         time.Time
}

// ReleaseWorkflowContinuationRecord is the latest materialized continuation
// projection for one exact workflow revision.
type ReleaseWorkflowContinuationRecord struct {
	OwnerID    string
	WorkflowID WorkflowID
	Revision   WorkflowRevision
	Payload    []byte
	UpdatedAt  time.Time
}

// WorkflowEffectStatus is the durable lifecycle of one external side effect.
type WorkflowEffectStatus string

const (
	WorkflowEffectStatusStarted   WorkflowEffectStatus = "started"
	WorkflowEffectStatusSucceeded WorkflowEffectStatus = "succeeded"
	WorkflowEffectStatusFailed    WorkflowEffectStatus = "failed"
	WorkflowEffectStatusUnknown   WorkflowEffectStatus = "unknown"
)

// ReleaseWorkflowEffectRecord fences one exact tracker, client, or image-host
// attempt. It contains only safe identity/fingerprint metadata.
type ReleaseWorkflowEffectRecord struct {
	OwnerID             string
	WorkflowID          WorkflowID
	OperationID         WorkflowOperationID
	EffectID            string
	Kind                string
	ScopeID             string
	SemanticFingerprint WorkflowFingerprint
	Status              WorkflowEffectStatus
	StartedAt           time.Time
	UpdatedAt           time.Time
	CompletedAt         *time.Time
	// Submission binds tracker-submission effects to repository-wide exact
	// content exclusion. It is nil for other external effects.
	Submission *SubmissionFenceAuthority
}

// ReleaseWorkflowWorkRecord is one durable operation lease and latest
// checkpoint. Checkpoint payload contains only safe operation state.
type ReleaseWorkflowWorkRecord struct {
	OwnerID        string
	WorkflowID     WorkflowID
	OperationID    WorkflowOperationID
	LeaseOwner     string
	LeaseExpiresAt time.Time
	Checkpoint     []byte
	UpdatedAt      time.Time
	CompletedAt    *time.Time
}

// ReleaseWorkflowDurabilityRepository persists accepted intent, immutable
// events, materialized continuation views, and fenced external attempts.
type ReleaseWorkflowDurabilityRepository interface {
	AcceptReleaseWorkflowIntent(context.Context, ReleaseWorkflowIntentRecord) (ReleaseWorkflowIntentRecord, bool, error)
	SaveReleaseWorkflowContinuation(context.Context, ReleaseWorkflowContinuationRecord) error
	AppendReleaseWorkflowEvents(context.Context, string, WorkflowID, []WorkflowEvent) ([]WorkflowEvent, error)
	LoadReleaseWorkflowEvents(context.Context, string, WorkflowID, uint64, int) ([]WorkflowEvent, error)
	// BeginReleaseWorkflowEffect may return the blocking local record with
	// ErrReleaseWorkflowEffectOutcomeUnknown for reconciliation, without admitting an attempt.
	BeginReleaseWorkflowEffect(context.Context, ReleaseWorkflowEffectRecord) (ReleaseWorkflowEffectRecord, bool, error)
	CompleteReleaseWorkflowEffect(context.Context, WorkflowEffectStatus, ReleaseWorkflowEffectRecord) error
	// LoadLatestReleaseWorkflowEffect prefers an unresolved scope fence, then an exact dry-run client
	// injection success, then the newest terminal receipt. Other effects only
	// use exact success to break terminal timestamp ties.
	LoadLatestReleaseWorkflowEffect(
		context.Context,
		string,
		WorkflowID,
		WorkflowExternalEffectKind,
		string,
		WorkflowFingerprint,
	) (ReleaseWorkflowEffectRecord, error)
	MarkReleaseWorkflowOperationEffectsUnknown(context.Context, string, WorkflowID, WorkflowOperationID, time.Time) error
	// RecoverLegacyReleaseWorkflowEffects fences every pre-active-input started
	// effect for one owner-scoped workflow and returns its required manual
	// reconciliation actions. It never creates a submission fence.
	RecoverLegacyReleaseWorkflowEffects(context.Context, string, WorkflowID, time.Time) ([]ReleaseWorkflowEffectRecord, error)
	ListLegacyReleaseWorkflowRecoveryWorkflowIDs(context.Context, string) ([]WorkflowID, error)
	ResolveReleaseWorkflowEffectUnknown(
		context.Context,
		string,
		WorkflowID,
		WorkflowExternalEffectKind,
		string,
		time.Time,
		...WorkflowExternalEffectReceipt,
	) error
	LoadReleaseWorkflowWork(context.Context, string, WorkflowID, WorkflowOperationID) (ReleaseWorkflowWorkRecord, error)
	ClaimReleaseWorkflowWork(context.Context, ReleaseWorkflowWorkRecord) error
	RenewReleaseWorkflowWork(context.Context, ReleaseWorkflowWorkRecord) error
	CheckpointReleaseWorkflowWork(context.Context, ReleaseWorkflowWorkRecord) error
	CompleteReleaseWorkflowWork(context.Context, ReleaseWorkflowWorkRecord) error
}

var (
	// ErrMissingReleaseStateRepository indicates incomplete repository composition.
	ErrMissingReleaseStateRepository = errors.New("api: release state repository is required")
	// ErrMissingPreparedReleaseRepository indicates incomplete prepared-generation persistence.
	ErrMissingPreparedReleaseRepository = errors.New("api: prepared release repository is required")
	// ErrMissingMetadataEvidenceRepository indicates incomplete lookup-evidence persistence.
	ErrMissingMetadataEvidenceRepository = errors.New("api: metadata evidence repository is required")
	// ErrMissingReleaseSelectionRepository indicates incomplete repository composition.
	ErrMissingReleaseSelectionRepository = errors.New("api: release selection repository is required")
	// ErrMissingHistoryRepository indicates incomplete repository composition.
	ErrMissingHistoryRepository = errors.New("api: history repository is required")
	// ErrMissingUploadLedgerRepository indicates incomplete repository composition.
	ErrMissingUploadLedgerRepository = errors.New("api: upload ledger repository is required")
	// ErrMissingTrackerStateRepository indicates incomplete repository composition.
	ErrMissingTrackerStateRepository = errors.New("api: tracker state repository is required")
	// ErrMissingMediaAssetRepository indicates incomplete repository composition.
	ErrMissingMediaAssetRepository = errors.New("api: media asset repository is required")
	// ErrMissingReleaseWorkflowStateRepository indicates incomplete workflow persistence.
	ErrMissingReleaseWorkflowStateRepository = errors.New("api: release workflow state repository is required")
	// ErrReleaseWorkflowStateNotFound hides absent and foreign-owner workflow rows.
	ErrReleaseWorkflowStateNotFound = errors.New("api: release workflow state not found")
	// ErrReleaseWorkflowRevisionConflict reports an optimistic workflow update conflict.
	ErrReleaseWorkflowRevisionConflict = errors.New("api: release workflow revision conflict")
	// ErrReleaseWorkflowIdempotencyConflict reports reuse of a creation key with different input.
	ErrReleaseWorkflowIdempotencyConflict = errors.New("api: release workflow idempotency conflict")
	// ErrReleaseWorkflowOperationNotFound hides absent and foreign-owner operation rows.
	ErrReleaseWorkflowOperationNotFound = errors.New("api: release workflow operation not found")
	// ErrReleaseWorkflowOperationConflict reports active-operation or operation idempotency conflicts.
	ErrReleaseWorkflowOperationConflict = errors.New("api: release workflow operation conflict")
	// ErrReleaseWorkflowOperationSequenceConflict reports a concurrent progress update.
	ErrReleaseWorkflowOperationSequenceConflict = errors.New("api: release workflow operation sequence conflict")
	// ErrReleaseWorkflowEffectOutcomeUnknown reports a prior started effect with no terminal receipt.
	ErrReleaseWorkflowEffectOutcomeUnknown = errors.New("api: release workflow external effect outcome is unknown")
	// ErrReleaseWorkflowEffectAlreadySucceeded reports a completed semantic effect that must not be replayed.
	ErrReleaseWorkflowEffectAlreadySucceeded = errors.New("api: release workflow external effect already succeeded")
	// ErrReleaseWorkflowEffectConflict reports invalid effect identity or lifecycle reuse.
	ErrReleaseWorkflowEffectConflict = errors.New("api: release workflow external effect conflict")
	// ErrSubmissionFenceNotFound reports no durable submission fence for one exact content/site key.
	ErrSubmissionFenceNotFound = errors.New("api: submission fence not found")
)

// RepositoryCapabilities is an immutable set of borrowed persistence
// capabilities. Construct it from one adapter so production capabilities share
// connection, retry, transaction, and lifecycle ownership.
type RepositoryCapabilities struct {
	releaseState     ReleaseStateRepository
	prepared         PreparedReleaseRepository
	metadataEvidence MetadataEvidenceRepository
	selections       ReleaseSelectionRepository
	history          HistoryRepository
	uploads          UploadLedgerRepository
	trackers         TrackerStateRepository
	media            MediaAssetRepository
	mediaReuse       MediaReuseRepository
	descriptionReuse DescriptionReuseRepository
	workflows        ReleaseWorkflowStateRepository
}

// RepositoryCapabilitiesFrom projects one adapter onto every repository seam.
// Call [RepositoryCapabilities.Validate] before installing the result.
func RepositoryCapabilitiesFrom(adapter any) RepositoryCapabilities {
	releaseState, _ := adapter.(ReleaseStateRepository)
	prepared, _ := adapter.(PreparedReleaseRepository)
	metadataEvidence, _ := adapter.(MetadataEvidenceRepository)
	selections, _ := adapter.(ReleaseSelectionRepository)
	history, _ := adapter.(HistoryRepository)
	uploads, _ := adapter.(UploadLedgerRepository)
	trackers, _ := adapter.(TrackerStateRepository)
	media, _ := adapter.(MediaAssetRepository)
	mediaReuse, _ := adapter.(MediaReuseRepository)
	descriptionReuse, _ := adapter.(DescriptionReuseRepository)
	workflows, _ := adapter.(ReleaseWorkflowStateRepository)
	return RepositoryCapabilities{
		releaseState:     releaseState,
		prepared:         prepared,
		metadataEvidence: metadataEvidence,
		selections:       selections,
		history:          history,
		uploads:          uploads,
		trackers:         trackers,
		media:            media,
		mediaReuse:       mediaReuse,
		descriptionReuse: descriptionReuse,
		workflows:        workflows,
	}
}

// NewRepositoryCapabilities constructs and validates borrowed capabilities
// projected from one adapter.
func NewRepositoryCapabilities(adapter any) (RepositoryCapabilities, error) {
	capabilities := RepositoryCapabilitiesFrom(adapter)
	if err := capabilities.Validate(); err != nil {
		return RepositoryCapabilities{}, err
	}
	return capabilities, nil
}

// Validate rejects missing and typed-nil capabilities before runtime use.
func (c RepositoryCapabilities) Validate() error {
	checks := []struct {
		value any
		err   error
	}{
		{value: c.releaseState, err: ErrMissingReleaseStateRepository},
		{value: c.prepared, err: ErrMissingPreparedReleaseRepository},
		{value: c.metadataEvidence, err: ErrMissingMetadataEvidenceRepository},
		{value: c.selections, err: ErrMissingReleaseSelectionRepository},
		{value: c.history, err: ErrMissingHistoryRepository},
		{value: c.uploads, err: ErrMissingUploadLedgerRepository},
		{value: c.trackers, err: ErrMissingTrackerStateRepository},
		{value: c.media, err: ErrMissingMediaAssetRepository},
		{value: c.workflows, err: ErrMissingReleaseWorkflowStateRepository},
	}
	for _, check := range checks {
		if isNilRepositoryCapability(check.value) {
			return check.err
		}
	}
	return nil
}

// IsZero reports whether no repository capabilities were supplied.
func (c RepositoryCapabilities) IsZero() bool {
	return c.releaseState == nil && c.prepared == nil && c.selections == nil && c.history == nil && c.uploads == nil &&
		c.metadataEvidence == nil && c.trackers == nil && c.media == nil && c.workflows == nil
}

// ReleaseState returns the borrowed release-state capability.
func (c RepositoryCapabilities) ReleaseState() ReleaseStateRepository { return c.releaseState }

// Prepared returns the borrowed whole-generation prepared-release capability.
func (c RepositoryCapabilities) Prepared() PreparedReleaseRepository { return c.prepared }

// MetadataEvidence returns the borrowed source-scoped lookup-evidence capability.
func (c RepositoryCapabilities) MetadataEvidence() MetadataEvidenceRepository {
	return c.metadataEvidence
}

// Selections returns the borrowed release-selection capability.
func (c RepositoryCapabilities) Selections() ReleaseSelectionRepository { return c.selections }

// History returns the borrowed history capability.
func (c RepositoryCapabilities) History() HistoryRepository { return c.history }

// Uploads returns the borrowed upload-ledger capability.
func (c RepositoryCapabilities) Uploads() UploadLedgerRepository { return c.uploads }

// Trackers returns the borrowed tracker-state capability.
func (c RepositoryCapabilities) Trackers() TrackerStateRepository { return c.trackers }

// Media returns the borrowed media-asset capability.
func (c RepositoryCapabilities) Media() MediaAssetRepository { return c.media }

// MediaReuse returns the optional durable media-reuse capability.
func (c RepositoryCapabilities) MediaReuse() MediaReuseRepository { return c.mediaReuse }

// DescriptionReuse returns the optional durable description-reuse capability.
func (c RepositoryCapabilities) DescriptionReuse() DescriptionReuseRepository {
	return c.descriptionReuse
}

// Workflows returns the borrowed durable public workflow-state capability.
func (c RepositoryCapabilities) Workflows() ReleaseWorkflowStateRepository { return c.workflows }

func isNilRepositoryCapability(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	kind := reflected.Kind()
	if kind == reflect.Chan || kind == reflect.Func || kind == reflect.Interface || kind == reflect.Map || kind == reflect.Pointer || kind == reflect.Slice {
		return reflected.IsNil()
	}
	return false
}
