// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"context"
	"strings"

	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/pkg/api"
)

func synopsis(meta api.UploadSubject) string {
	if meta.ProviderMetadata.TMDB == nil {
		return ""
	}
	return strings.TrimSpace(meta.ProviderMetadata.TMDB.Overview)
}

func validationPolicy() trackers.ValidationPolicyBinding {
	return trackers.ValidationPolicyBinding{
		ID: "standalone-yemapt-constructibility-v1",
		Check: func(ctx context.Context, subject api.TrackerValidationSubject, _ api.Logger) ([]api.RuleFailure, error) {
			meta := standalone.UploadSubjectForValidation(subject)
			var failures []api.RuleFailure
			if category(meta) == "" {
				failures = append(failures, trackers.NewRuleFailure("unsupported_category", "YemaPT needs a movie or TV category", api.RuleDispositionStrict))
			}
			if meta.Identity.IMDBID == 0 && synopsis(meta) == "" {
				failures = append(failures, trackers.NewRuleFailure("missing_description", "YemaPT needs an IMDb ID or synopsis", api.RuleDispositionStrict))
			}
			return failures, ctx.Err()
		},
	}
}
