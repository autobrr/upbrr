// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

// Package comparisonfixture supports tests that run native FFmpeg comparisons.
package comparisonfixture

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/filelock"
)

func lockPath() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate user cache: %w", err)
	}
	return filepath.Join(cache, "upbrr-test", "native-comparison.lock"), nil
}

// Serialize holds the shared native comparison lock through the test's cleanup.
// Call it in a sequential top-level test. A parallel lock waiter can otherwise
// occupy a slot needed by the lock owner's parallel subtests.
func Serialize(t *testing.T) {
	t.Helper()
	path, err := lockPath()
	if err != nil {
		t.Fatalf("locate native comparison lock: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create native comparison lock directory: %v", err)
	}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		// Leave time to report a lock wait before the test binary times out.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	started := time.Now()
	lock, err := filelock.AcquireContext(ctx, path)
	waited := time.Since(started).Round(time.Millisecond)
	if err != nil {
		t.Fatalf("acquire native comparison test lock after %s: %v", waited, err)
	}
	t.Logf("acquired native comparison test lock after %s", waited)
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Errorf("release native comparison test lock: %v", err)
		}
	})
}

// Command bounds CPU use for a fixture command with one input and one output.
// FFmpeg applies codec options to the next file, so set threads on both sides.
func Command(ctx context.Context, executable string, input []string, output ...string) *exec.Cmd {
	args := []string{"-hide_banner", "-loglevel", "error", "-cpucount", "1", "-filter_threads", "1", "-threads", "1"}
	args = append(args, input...)
	args = append(args, "-threads", "1")
	//nolint:gosec // G204: Test code supplies the FFmpeg binary and synthetic fixture arguments.
	return exec.CommandContext(ctx, executable, append(args, output...)...)
}
