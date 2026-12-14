// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"slices"
	"time"
)

// DupeEntry is one backend adapter's private duplicate-search hit.
type DupeEntry struct {
	// TVScope preserves explicit season zero and bounded episode membership.
	// Nil permits legacy title fallback; an empty scope means membership is unknown.
	TVScope *DupeTVScope
	// DisplayNameOnly marks titles that can describe multiple distinct releases.
	DisplayNameOnly bool `json:",omitempty"`
	Evidence        DupeReleaseEvidence
	// ResolutionConflicts records incompatible structured resolutions when no single Res is authoritative.
	ResolutionConflicts []string `json:",omitempty"`
	// EnglishSubtitles records positive inspected subtitle-language evidence, never a title inference.
	EnglishSubtitles      bool
	EnglishSubtitlesKnown bool

	// TrackerSlot is opaque tracker-native slot evidence, which may be partial.
	TrackerSlot   string
	Name          string
	SizeBytes     int64
	SizeKnown     bool
	SizeText      string
	Files         []string
	FileCount     int
	Trumpable     bool
	Link          string
	Download      string
	Flags         []string
	FlagsPresent  bool
	FlagsComplete bool
	HDR           HDRFacts
	ID            string
	Type          string
	CanonicalType string
	Res           string
	Category      string
	Source        string
	Codec         string
	Container     string
	Provider      string
	ProviderIDs   []TrackerProviderID
	Group         string
	ReleaseOrigin string
	Edition       string
	Region        string
	ThreeD        string
	Repack        string
	Attributes    map[string]string
	Season        int
	Episode       int
	Pack          bool
	Internal      bool
	MediaInfo     string
	BDInfo        string
	Description   string
}

// DupeTVScope records numbered TV membership without inferring a whole season.
// A nil Season is unknown. Empty Episodes means membership is unknown, and
// nonempty Episodes is the complete known set, including gaps.
type DupeTVScope struct {
	Season   *int  `json:"season,omitempty"`
	Episodes []int `json:"episodes,omitempty"`
	// FromFiles retains the partial provenance of filename-derived membership.
	FromFiles bool `json:"fromFiles,omitempty"`
}

// Clone detaches mutable numbered scope evidence at operation boundaries.
func (s *DupeTVScope) Clone() *DupeTVScope {
	if s == nil {
		return nil
	}
	clone := *s
	if s.Season != nil {
		clone.Season = new(*s.Season)
	}
	clone.Episodes = slices.Clone(s.Episodes)
	return &clone
}

// DupeRelation is one directional proposed-to-candidate relationship.
type DupeRelation string

const (
	DupeRelationExactDuplicate       DupeRelation = "exact_duplicate"
	DupeRelationExistingPreferred    DupeRelation = "existing_preferred"
	DupeRelationSameSlot             DupeRelation = "same_slot"
	DupeRelationProposedTrumps       DupeRelation = "proposed_trumps"
	DupeRelationCoexists             DupeRelation = "coexists"
	DupeRelationManualReview         DupeRelation = "manual_review"
	DupeRelationInsufficientEvidence DupeRelation = "insufficient_evidence"
)

// DupeReason pairs a stable evaluator code with a public-safe explanation.
type DupeReason struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// DupeCandidateEvaluation is one sanitized per-candidate decision.
// EvidenceStatus describes HDR evidence only; other comparison dimensions
// may still be incomplete.
type DupeCandidateEvaluation struct {
	EvidenceFingerprint WorkflowFingerprint `json:"evidenceFingerprint,omitempty"`

	ID             string            `json:"id,omitempty"`
	Name           string            `json:"name"`
	Link           string            `json:"link,omitempty"`
	SizeBytes      int64             `json:"sizeBytes,omitempty"`
	Relation       DupeRelation      `json:"relation"`
	Reasons        []DupeReason      `json:"reasons"`
	Flags          []string          `json:"flags,omitempty"`
	HDR            HDRFacts          `json:"hdr"`
	Category       string            `json:"category,omitempty"`
	Type           string            `json:"type,omitempty"`
	Resolution     string            `json:"resolution,omitempty"`
	Source         string            `json:"source,omitempty"`
	Codec          string            `json:"codec,omitempty"`
	Container      string            `json:"container,omitempty"`
	Provider       string            `json:"provider,omitempty"`
	Group          string            `json:"group,omitempty"`
	ReleaseOrigin  string            `json:"releaseOrigin,omitempty"`
	Edition        string            `json:"edition,omitempty"`
	Region         string            `json:"region,omitempty"`
	ThreeD         string            `json:"threeD,omitempty"`
	Repack         string            `json:"repack,omitempty"`
	Season         int               `json:"season,omitempty"`
	Episode        int               `json:"episode,omitempty"`
	Date           string            `json:"date,omitempty"`
	Pack           bool              `json:"pack"`
	Internal       bool              `json:"internal"`
	Trumpable      bool              `json:"trumpable"`
	EvidenceStatus HDREvidenceStatus `json:"evidenceStatus"`
}

// DupeSearchEvidence is the safe completion state of one tracker search.
type DupeSearchEvidence struct {
	Complete       bool   `json:"complete"`
	Pages          int    `json:"pages"`
	CandidateCount int    `json:"candidateCount"`
	Scope          string `json:"scope,omitempty"`
	// WorkScope reports how the search was bound to one work
	// (provider_id, tracker_group, or title_fallback).
	WorkScope string `json:"workScope,omitempty"`
	// WrongWorkCount is the number of returned rows excluded because they
	// belonged to a conflicting work.
	WrongWorkCount int      `json:"wrongWorkCount,omitempty"`
	Warnings       []string `json:"warnings,omitempty"`
}

// DupeEpisodeMatch identifies an episode-level match found inside a duplicate
// search result, including season packs that contain the requested episode.
type DupeEpisodeMatch struct {
	ID       string
	Name     string
	Link     string
	Tracker  string
	Internal bool
}

// DupeMatch is private retained authority for the selected candidate and any
// cross-seed injection evidence.
type DupeMatch struct {
	FilenameMatch             string
	FileCountMatch            int
	SizeMatch                 string
	TrumpableID               string
	MatchedID                 string
	MatchedName               string
	MatchedLink               string
	MatchedDownload           string
	MatchedReason             string
	SeasonPackExists          bool
	SeasonPackName            string
	SeasonPackLink            string
	SeasonPackID              string
	SeasonPackContainsEpisode bool
	MatchedEpisodeIDs         []DupeEpisodeMatch
}

// DupeCheckResult is the sanitized duplicate-search outcome for one tracker.
// Private adapter payloads and download authority are retained separately.
type DupeCheckResult struct {
	// RequiresStaffToken requires explicit owner attestation before overriding
	// duplicate or incomplete-search evidence; it carries no token contents.
	RequiresStaffToken    bool
	Tracker               string
	CanonicalReleaseName  string
	UploadReleaseName     string
	ProjectionFingerprint WorkflowFingerprint
	CriteriaFingerprint   WorkflowFingerprint
	ProjectionStatus      ReadinessStatus
	PolicyID              string
	PolicyFingerprint     WorkflowFingerprint
	TargetFingerprint     WorkflowFingerprint
	SearchFingerprint     WorkflowFingerprint
	Search                DupeSearchEvidence
	Evaluations           []DupeCandidateEvaluation
	// ReviewReasons require target-level policy acknowledgement, even without candidates.
	ReviewReasons []DupeReason
	HasDupes      bool
	Notes         []string
	Skipped       bool
	SkipReason    string
	// SkipCode is a stable machine-readable skip reason.
	SkipCode  string
	Status    string
	Error     string
	CheckedAt time.Time `ts_type:"string"`
}

// DupeCheckSummary groups duplicate-search results for one prepared source
// path.
type DupeCheckSummary struct {
	SourcePath string
	Results    []DupeCheckResult
	Notes      []string
}
