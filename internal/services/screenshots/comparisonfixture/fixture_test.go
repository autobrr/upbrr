// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package comparisonfixture

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/filelock"
)

func TestLockSurvivesContentionAndOwnerExit(t *testing.T) {
	const child = "UPBRR_TEST_COMPARISON_LOCK_CHILD"
	if os.Getenv(child) == "1" {
		Serialize(t)
		if _, err := os.Stdout.WriteString("locked\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}
	cache := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CACHE_HOME", "HOME"} {
		t.Setenv(key, cache)
	}
	path, err := lockPath()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestLockSurvivesContentionAndOwnerExit$")
	cmd.Env = append(cmd.Environ(), child+"=1")
	cmd.Stderr = os.Stderr
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "locked\n" || err != nil {
		t.Fatalf("lock owner did not signal readiness: %q %v", line, err)
	}
	wait, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if lock, err := filelock.AcquireContext(wait, path); !errors.Is(err, context.DeadlineExceeded) {
		if lock != nil {
			_ = lock.Close()
		}
		t.Fatalf("competing acquisition did not time out: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("terminate lock owner: %v", err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("lock owner completed normally")
	}
	lock, err := filelock.AcquireContext(ctx, path)
	if err != nil {
		t.Fatalf("acquire native comparison lock after owner exit: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}
