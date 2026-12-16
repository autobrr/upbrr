// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/pkg/api"
)

func mediaInfo(meta api.UploadSubject) string {
	return commonhttp.ReadOptionalFile(meta.MediaInfoTextPath)
}
