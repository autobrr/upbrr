// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"errors"

	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/sourcelayout"
	trackerauth "github.com/autobrr/upbrr/internal/trackers/auth"
	"github.com/autobrr/upbrr/pkg/api"
)

// classifyOperationError maps internal causes to stable frontend-safe recovery
// contracts while retaining the original error as the wrapped cause.
func classifyOperationError(operation api.OperationKind, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := api.AsOperationFailure(err); ok {
		return err
	}
	failure := api.OperationFailure{
		Code:      api.OperationFailureInternal,
		Operation: operation,
		Message:   "The operation could not be completed.",
		Recovery:  api.OperationRecoveryRetry,
	}
	if hdrFailure, ok := api.AsHDRAnalysisFailure(err); ok {
		failure.Code, failure.Message, failure.HDRAnalysisCode = api.OperationFailureHDRAnalysis, hdrFailure.Message, hdrFailure.Code
		switch hdrFailure.Code {
		case api.HDRAnalysisFailureInvalidSelection:
			failure.Recovery = api.OperationRecoveryEditInput
		case api.HDRAnalysisFailureStaleSource, api.HDRAnalysisFailureAmbiguousBinding:
			failure.Recovery = api.OperationRecoveryRefreshRelease
		case api.HDRAnalysisFailureAbsent, api.HDRAnalysisFailureUnsupportedInput, api.HDRAnalysisFailureUnsupportedMetadata,
			api.HDRAnalysisFailureInvalidBitstream, api.HDRAnalysisFailureIncomplete, api.HDRAnalysisFailureResourceLimit,
			api.HDRAnalysisFailureRead, api.HDRAnalysisFailureOutput, api.HDRAnalysisFailureCanceled, api.HDRAnalysisFailureInterrupted,
			api.HDRAnalysisFailureResourceUnavailable:
		}
		return api.NewOperationError(failure, err)
	}
	if operation == api.OperationKindAudioAnalysis {
		failure.Code = api.OperationFailureAudioAnalysis
		failure.Message = "Audio analysis could not be completed."
		if audioFailure, ok := api.AsAudioAnalysisFailure(err); ok {
			failure.AudioAnalysisCode = audioFailure.Code
			failure.Message = audioFailure.Message
			switch audioFailure.Code {
			case api.AudioAnalysisFailureInvalidSelection:
				failure.Recovery = api.OperationRecoveryEditInput
			case api.AudioAnalysisFailureStaleSource, api.AudioAnalysisFailureAmbiguousBinding:
				failure.Recovery = api.OperationRecoveryRefreshRelease
			case api.AudioAnalysisFailureNoAudio,
				api.AudioAnalysisFailureUnsupportedSource,
				api.AudioAnalysisFailureUnsupportedLayout,
				api.AudioAnalysisFailureUnsupportedCodec:
				failure.Recovery = api.OperationRecoveryNone
			case api.AudioAnalysisFailureFFmpegUnavailable,
				api.AudioAnalysisFailureDecode,
				api.AudioAnalysisFailureMalformedPCM,
				api.AudioAnalysisFailureOutput,
				api.AudioAnalysisFailureResourceUnavailable,
				api.AudioAnalysisFailureInterrupted,
				api.AudioAnalysisFailureCanceled:
				// Keep the default retry recovery.
			}
			return api.NewOperationError(failure, err)
		}
	}
	var stale *preparedrelease.StalePreparationError
	var incompatible *preparedrelease.IncompatiblePreparationError
	var missing *api.MissingRequirementError
	var rescan *api.BDMVRescanRequiredError
	var playlistRequired *api.PlaylistSelectionRequiredError
	var invalidPlaylist *api.InvalidPlaylistSelectionError
	var authRequired *trackerauth.AuthRequiredError
	var needs2FA *trackerauth.Needs2FAError
	var pin *api.ClientTorrentPinError
	switch {
	case errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown):
		failure.Code = api.OperationFailureUnknownOutcome
		failure.Message = "An earlier external operation has an unknown outcome. Recover the interrupted input and confirm its outcome before continuing."
		failure.Recovery = api.OperationRecoveryConfirm
	case errors.Is(err, api.ErrActiveInputBusy):
		failure.Code = api.OperationFailureActiveInputBusy
		failure.Message = "Another input is active. Close it or wait for its work to finish."
		failure.Recovery = api.OperationRecoveryReviewAgain
	case errors.Is(err, api.ErrActiveInputChanged), errors.Is(err, api.ErrActiveInputLeaseLost):
		failure.Code = api.OperationFailureStaleReview
		failure.Message = "The active input changed. Reload its current state before continuing."
		failure.Recovery = api.OperationRecoveryReviewAgain
	case errors.Is(err, preparedrelease.ErrSourceChanged):
		failure.Code = api.OperationFailureStaleGeneration
		failure.Message = "The source changed. Open the input again."
		failure.Recovery = api.OperationRecoveryRefreshRelease
	case errors.Is(err, errTorrentSourceChanged):
		failure.Code = api.OperationFailureStaleGeneration
		failure.Message = "Client torrents changed since preparation. Prepare the input again."
		failure.Recovery = api.OperationRecoveryRefreshRelease
	case errors.As(err, &pin):
		failure.Code = api.OperationFailureInvalidInput
		failure.Message = "The requested client torrent cannot be used: " + pin.Reason + "."
		failure.Recovery = api.OperationRecoveryEditInput
	case errors.Is(err, errTorrentSourceRequiresHash):
		failure.Code = api.OperationFailureInvalidInput
		failure.Message = "Creating a new torrent from the local files requires hashing. Change the torrent choice or remove the no-hash option."
		failure.Recovery = api.OperationRecoveryEditInput
	case errors.Is(err, api.ErrPreparationSourceRequired):
		failure.Code = api.OperationFailureInvalidSource
		failure.Message = "A source path is required."
		failure.Recovery = api.OperationRecoveryEditInput
	case errors.Is(err, sourcelayout.ErrSourceNotFound):
		failure.Code = api.OperationFailureInvalidSource
		failure.Message = "The source path is unavailable."
		failure.Recovery = api.OperationRecoveryEditInput
	case errors.As(err, &playlistRequired):
		failure.Code = api.OperationFailureMissingPrerequisite
		failure.Message = "Select at least one Blu-ray playlist before preparing the release."
		failure.Recovery = api.OperationRecoveryCompletePrerequisite
	case errors.As(err, &invalidPlaylist):
		failure.Code = api.OperationFailureInvalidInput
		failure.Message = "The Blu-ray playlist selection is invalid."
		failure.Recovery = api.OperationRecoveryEditInput
	case errors.As(err, &rescan):
		failure.Code = api.OperationFailureConfirmationRequired
		failure.Message = "Blu-ray playlist changes require confirmation before rescanning."
		failure.Recovery = api.OperationRecoveryConfirm
	case errors.As(err, &stale):
		failure.Code = api.OperationFailureStaleGeneration
		failure.Message = "The prepared release changed. Refresh it before continuing."
		failure.Recovery = api.OperationRecoveryRefreshRelease
	case errors.As(err, &incompatible):
		failure.Code = api.OperationFailureIncompatibleGeneration
		failure.Message = "The prepared release is incompatible. Prepare it again."
		failure.Recovery = api.OperationRecoveryRefreshRelease
	case errors.As(err, &missing):
		failure.Code = api.OperationFailureMissingPrerequisite
		failure.Message = missing.Error()
		failure.Recovery = api.OperationRecoveryCompletePrerequisite
	case errors.As(err, &authRequired), errors.As(err, &needs2FA):
		failure.Code = api.OperationFailureTrackerAuthRequired
		failure.Message = "Tracker authentication is required."
		failure.Recovery = api.OperationRecoveryAuthenticateTrackers
	case errors.Is(err, internalerrors.ErrInvalidInput):
		failure.Code = api.OperationFailureInvalidInput
		failure.Message = "The operation input is invalid."
		failure.Recovery = api.OperationRecoveryEditInput
	}
	return api.NewOperationError(failure, err)
}
