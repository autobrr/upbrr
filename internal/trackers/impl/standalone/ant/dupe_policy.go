// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package ant

import (
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/rls"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

func duplicatePolicy() *trackers.DupePolicy {
	return &trackers.DupePolicy{
		ID:                         "ant/duplicate/v11",
		EvidenceID:                 "ant-slots-staff-overrides",
		SearchScope:                trackers.DupeSearchScope{MaxPages: 100},
		TargetSlot:                 resolveTargetSlot,
		CompareSlots:               compareSlots,
		StaffTokenOverride:         true,
		StaffTokenOverrideRequired: requiresStaffToken,
		DecisionInputs:             trumpDecisionInputs,
		Questionnaire:              duplicateTrumpQuestionnaireFields,
	}
}

func resolveTargetTVScope(meta api.UploadSubject) *api.DupeTVScope {
	if !meta.MultipleEpisodes {
		return nil
	}
	var season *int
	if meta.SeasonInt > 0 || strings.TrimSpace(meta.SeasonStr) != "" {
		season = new(meta.SeasonInt)
	}
	return dupe.NumberedTVScopeFromFiles(meta.FileList, len(meta.FileList), season)
}

func resolveTargetSlot(meta api.UploadSubject) string {
	kind := strings.ToUpper(strings.TrimSpace(meta.Type))
	if fullDisc(meta) {
		kind = "DISC"
	}
	return antSlot(kind, meta.Source, meta.Release.Resolution, meta.VideoCodec, resolveFlags(meta), discCountry(meta.Region), true)
}

// antSlot encodes kind, resolution tier, HDR or disc source, disc country, and
// edition flags in five slash-separated components. Unsupported 3D tiers return empty text.
// Unknown components remain '?' so independently proved variants can coexist.
func antSlot(kind, source, resolution, codec string, flags []string, country string, flagsComplete bool) string {
	tier := "?"
	switch strings.ToLower(strings.TrimSpace(resolution)) {
	case "480p", "480i", "576p", "576i", "sd":
		tier = "SD"
	case "720p":
		tier = "720"
	case "1080p", "1080i":
		tier = "1080"
	case "2160p":
		tier = "2160"
	}
	upperFlags, known := slotFlags(flags)
	known = known && flagsComplete
	slotKind := "?"
	switch {
	case !known:
	case slices.Contains(upperFlags, "3D"):
		if tier != "1080" {
			return ""
		}
		slotKind = "3D"
	case strings.EqualFold(kind, "REMUX") || slices.Contains(upperFlags, "REMUX"):
		slotKind = "Remux"
	case strings.EqualFold(kind, "DISC"):
		if country == "" {
			country = "?"
		}
		slotKind = "FullDisc"
	case strings.EqualFold(codec, "AV1"):
		slotKind = "AV1"
	case strings.TrimSpace(codec) == "":
	case resolveMediaSource(source) == "WEB":
		slotKind = "WEB"
	case source != "" && resolveMediaSource(source) != "Unknown" && resolveMediaSource(source) != "Other":
		slotKind = "Encode"
	}
	rangeSlot := ""
	switch slotKind {
	case "?":
		rangeSlot = "?"
	case "FullDisc":
		// DVD and Blu-ray discs remain distinct even when their tiers overlap.
		rangeSlot = "?"
		if discSource := resolveMediaSource(source); discSource == "DVD" || discSource == "BluRay" || discSource == "HDDVD" {
			rangeSlot = discSource
		}
	case "Encode", "WEB":
		hdr := slices.Contains(upperFlags, "HDR10")
		dv := slices.Contains(upperFlags, "DV")
		rangeSlot = "SDR"
		switch {
		case tier == "?":
			rangeSlot = "?"
		case tier == "1080" && (hdr || dv):
			rangeSlot = "HDR"
		case tier == "2160":
			switch {
			case hdr && dv:
				rangeSlot = "DV+HDR"
			case dv:
				rangeSlot = "DV"
			case hdr:
				rangeSlot = "HDR"
			}
		}
	}
	if slotKind != "FullDisc" {
		country = ""
	}
	editions := make([]string, 0, 6)
	for _, flag := range []string{"DIRECTORS", "EXTENDED", "UNCUT", "UNRATED", "IMAX", "CRITERION", "4KREMASTER"} {
		if slices.Contains(upperFlags, flag) {
			editions = append(editions, flag)
		}
	}
	if !known {
		editions = []string{"?"}
	}
	return strings.Join([]string{slotKind, tier, rangeSlot, country, strings.Join(editions, "+")}, "/")
}

// slotFlags uppercases recognized native flags; an unknown flag makes the list incomplete.
func slotFlags(flags []string) ([]string, bool) {
	upperFlags := make([]string, 0, len(flags))
	for _, flag := range flags {
		upper := strings.ToUpper(flag)
		if upper == "REMASTERED" {
			upper = "4KREMASTER"
		}
		switch upper {
		case "DIRECTORS",
			"EXTENDED",
			"UNCUT",
			"UNRATED",
			"IMAX",
			"CRITERION",
			"4KREMASTER",
			"HDR10",
			"DV",
			"ATMOS",
			"ENGLISHDUB",
			"DUALAUDIO",
			"COMMENTARY",
			"REMUX",
			"3D":
			upperFlags = append(upperFlags, upper)
		default:
			return nil, false
		}
	}
	return upperFlags, true
}

// compareSlots lets known native differences coexist and requires review for
// unresolved or contradictory evidence. An existing encode can close a proposed
// WEB slot, so comparison is directional.
func compareSlots(target, candidate string, targetNames []string, candidateName string, evidence trackers.DupeSlotEvidence) api.DupeRelation {
	proposed, existing := strings.Split(target, "/"), strings.Split(candidate, "/")
	if len(proposed) != 5 || len(existing) != 5 {
		return api.DupeRelationManualReview
	}
	// Tier differences do not depend on codec, source, HDR or title flags.
	if evidence.ResolutionDistinct && differentKnownSlotPart(proposed[1], existing[1]) {
		return api.DupeRelationCoexists
	}
	kindConflict, editionConflict := slotTitleConflicts(existing, candidateName)
	for _, name := range targetNames {
		kind, edition := slotTitleConflicts(proposed, name)
		kindConflict = kindConflict || kind
		editionConflict = editionConflict || edition
	}
	if kindConflict {
		return api.DupeRelationManualReview
	}
	if evidence.Contradictory || editionConflict {
		// A codec conflict can change an encode's slot but cannot make a
		// structurally confirmed encode or remux a full disc.
		discAndRemux := proposed[0] == "FullDisc" && existing[0] == "Remux" || proposed[0] == "Remux" && existing[0] == "FullDisc"
		discAndEncode := proposed[0] == "FullDisc" && (existing[0] == "Encode" || existing[0] == "AV1") ||
			(proposed[0] == "Encode" || proposed[0] == "AV1") && existing[0] == "FullDisc"
		if discAndEncode && evidence.ResolutionContradictory {
			return api.DupeRelationManualReview
		}
		compatibleTier := (proposed[1] != "?" || existing[1] != "?") && !differentKnownSlotPart(proposed[1], existing[1])
		if discAndRemux || discAndEncode && compatibleTier {
			if evidence.DeclaredTypeDistinct {
				return api.DupeRelationCoexists
			}
			// The derived media class can still reflect a contradicted declared type.
			return api.DupeRelationManualReview
		}
		if evidence.MediaClassDistinct && differentKnownSlotPart(proposed[0], existing[0]) &&
			(proposed[0] != "WEB" || existing[0] != "Encode") {
			return api.DupeRelationCoexists
		}
		return api.DupeRelationManualReview
	}
	if differentKnownSlotPart(proposed[1], existing[1]) {
		return api.DupeRelationCoexists
	}
	if proposed[0] == "?" || existing[0] == "?" {
		return api.DupeRelationManualReview
	}
	if proposed[0] == "WEB" && existing[0] == "Encode" {
		existing[0] = "WEB"
		if proposed[4] == "" {
			existing[4] = ""
		}
	} else if proposed[0] != existing[0] {
		return api.DupeRelationCoexists
	}
	unknown := false
	for index := range proposed {
		if proposed[index] == "?" || existing[index] == "?" {
			unknown = true
		} else if proposed[index] != existing[index] {
			return api.DupeRelationCoexists
		}
	}
	if unknown {
		return api.DupeRelationManualReview
	}
	return api.DupeRelationSameSlot
}

func differentKnownSlotPart(proposed, existing string) bool {
	return proposed != "?" && existing != "?" && proposed != existing
}

var title4KRemaster = regexp.MustCompile(`(?i)\b4k[ ._-]*remaster(?:ed)?\b`)

// slotTitleConflicts separates 3D kind conflicts from independent edition conflicts.
// Missing title markers and incomplete flags cannot establish a contradiction.
func slotTitleConflicts(slot []string, name string) (kindConflict, editionConflict bool) {
	if slot[4] == "?" {
		return false, false
	}
	metadata, bounded := dupe.TrackerTitleMetadata(rls.ParseString(name))
	if !bounded {
		return false, false
	}
	tags, _ := rls.ParseTagsString(metadata)
	var editions []string
	meta := api.UploadSubject{}
	for _, tag := range tags {
		switch {
		case tag.Is(rls.TagTypeCut, rls.TagTypeEdition, rls.TagTypeCollection):
			editions = append(editions, strings.ReplaceAll(tag.Normalize(), ".", " "))
		case tag.Is(rls.TagTypeOther) && tag.Other() == "3D", tag.Is(rls.TagTypeSource) && tag.Source() == "BluRay3D":
			meta.Is3D = "3D"
		}
	}
	if title4KRemaster.MatchString(metadata) {
		editions = append(editions, "4K Remaster")
	}
	meta.Edition = strings.Join(editions, " ")
	for _, flag := range resolveFlags(meta) {
		if flag == "Remastered" {
			flag = "4KRemaster"
		}
		if flag == "3D" {
			kindConflict = slot[0] != "3D"
		} else if !slices.Contains(strings.Split(slot[4], "+"), strings.ToUpper(flag)) {
			editionConflict = true
		}
	}
	return kindConflict, editionConflict
}

// requiresStaffToken preserves staff attestation for exact matches and ordinary
// uploads. Guru intent changes only that attestation, never the duplicate result.
func requiresStaffToken(cfg config.TrackerConfig, subject api.DuplicateSubject, evaluations []api.DupeCandidateEvaluation) bool {
	if subject.Projection == nil {
		return true
	}
	intended, _ := intendedTrump(trackers.PreparationInput{
		TrackerConfig: cfg,
		Meta:          api.UploadSubject{SourcePath: subject.SourcePath, Identity: subject.Identity},
		Projection:    subject.Projection,
	})
	if !intended {
		return true
	}
	return slices.ContainsFunc(evaluations, func(candidate api.DupeCandidateEvaluation) bool {
		return candidate.Relation == api.DupeRelationExactDuplicate
	})
}
