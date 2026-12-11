//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/update"
)

func TestDesktopUpdateWaitsForItsOwnStatusAndParentExit(t *testing.T) {
	cli := filepath.Join(t.TempDir(), "sovrel")
	write := func(request, state string) {
		t.Helper()
		data, err := json.Marshal(update.DesktopUpdateStatus{Request: request, State: state, Message: "test update failure"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cli+".update-status.json", data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("previous", "ready")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	if err := waitUnixDesktopUpdate(ctx, cli, "current", "ready", 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the previous request satisfied the new one: %v", err)
	}
	cancel()
	write("current", "ready")
	if err := waitUnixDesktopUpdate(t.Context(), cli, "current", "ready", 0); err != nil {
		t.Fatal(err)
	}
	write("current", "failed")
	if err := waitUnixDesktopUpdate(t.Context(), cli, "current", "ready", 0); err == nil || err.Error() != "test update failure" {
		t.Errorf("a staging failure did not reach the running app: %v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := waitUnixDesktopUpdate(ctx, cli, "current", "complete", os.Getpid()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the reopener would run before the original app exited: %v", err)
	}
	if err := waitUnixDesktopUpdate(t.Context(), cli, "current", "complete", 0); err != nil {
		t.Errorf("a failed swap should allow the previous app to reopen: %v", err)
	}
}
