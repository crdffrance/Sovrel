//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestElevatedDesktopRejectsCustomProfile(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires an elevated Windows token")
	}
	t.Setenv("SOVREL_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	if _, err := ensureDesktopElevation(nil); err == nil || !strings.Contains(err.Error(), "cannot open a custom") {
		t.Fatalf("elevated desktop accepted custom profile: %v", err)
	}
}
