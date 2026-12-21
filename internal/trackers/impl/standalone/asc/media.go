// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var ascReportedName = regexp.MustCompile(`(?m)^Complete name[ \t]*:[ \t]*(.+)$`)

func ascUploadMediaInfo(report string) string {
	return strings.TrimSpace(ascReportedName.ReplaceAllStringFunc(report, func(line string) string {
		name := strings.TrimSpace(ascReportedName.FindStringSubmatch(line)[1])
		return "Complete name : " + name[strings.LastIndexAny(name, `/\`)+1:]
	}))
}

func intString(value int) string {
	if value <= 0 {
		return ""
	}
	return strconv.Itoa(value)
}

func readTextFile(path string) (string, error) {
	payload, err := os.ReadFile(strings.TrimSpace(path))
	if err != nil {
		return "", fmt.Errorf("trackers: ASC read text file: %w", err)
	}
	return strings.ReplaceAll(string(payload), "\r", ""), nil
}

func readTextFileNoErr(path string) string {
	value, _ := readTextFile(path)
	return value
}
