//go:build windows

package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/privatefile"
)

func TestAgentRetriesConfigAfterTransientSharingViolation(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	cache := filepath.Join(dir, "cache")
	vault := filepath.Join(dir, "vault.json")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vault, []byte("initialized"), 0600); err != nil {
		t.Fatal(err)
	}
	content := []byte(fmt.Sprintf("host: test\ncache_dir: %q\nlocal_vault: %q\nbackup_interval: 12h\nbackups:\n  - name: test\n    roots:\n      - name: source\n        path: %q\n", cache, vault, dir))
	if err := os.WriteFile(config, content, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(config, 0600); err != nil {
		t.Fatal(err)
	}
	last := time.Now().Add(-time.Hour)
	if err := saveDaemonState(cache, daemonState{LastSuccess: last}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, config, io.Discard, io.Discard) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("agent failed: %v", err)
		}
	})
	waitState := func(want func(daemonState) bool) daemonState {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			state, err := readDaemonState(cache)
			if err != nil {
				t.Fatal(err)
			}
			if want(state) {
				return state
			}
			if time.Now().After(deadline) {
				t.Fatalf("agent did not update state; last=%+v", state)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitState(func(state daemonState) bool { return state.PID != 0 && state.Next.Equal(last.Add(12*time.Hour)) })

	name, err := windows.UTF16PtrFromString(config)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	locked := os.NewFile(uintptr(handle), config)
	defer locked.Close()
	needle := []byte("backup_interval: 12h")
	index := bytes.Index(content, needle)
	if index < 0 {
		t.Fatal("test fixture has no backup interval")
	}
	if _, err := locked.WriteAt([]byte("off"), int64(index+len("backup_interval: "))); err != nil {
		t.Fatal(err)
	}
	if err := locked.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config); err != nil {
		t.Fatalf("Windows did not expose the changed config while reads were locked: %v", err)
	}
	waitState(func(state daemonState) bool { return state.PID != 0 && state.LastError != "" })
	if err := locked.Close(); err != nil {
		t.Fatal(err)
	}
	waitState(func(state daemonState) bool { return state.PID != 0 && state.Next.IsZero() })
}
