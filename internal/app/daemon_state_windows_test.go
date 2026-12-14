//go:build windows

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadDaemonStateFileWindowsRejectsLargeAndLinked(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state.json")
	if err := os.WriteFile(state, []byte(`{"state":"running"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := readDaemonStateFile(state); err != nil || string(data) != `{"state":"running"}` {
		t.Fatalf("read regular state: %q, %v", data, err)
	}
	if err := os.Truncate(state, maxDaemonRecordSize+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readDaemonStateFile(state); err == nil {
		t.Fatal("oversized state accepted")
	}
	linked := filepath.Join(dir, "state-link.json")
	if err := os.Symlink(state, linked); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "privilege") {
			t.Skip("symbolic links require Windows developer mode or privilege")
		}
		t.Fatal(err)
	}
	if _, err := readDaemonStateFile(linked); err == nil {
		t.Fatal("linked state accepted")
	}
}
