//go:build windows

package main

import (
	"errors"
	"os"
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

func TestDesktopApproval(t *testing.T) {
	denied := &os.PathError{Op: "open", Path: "config.yaml", Err: windows.ERROR_ACCESS_DENIED}
	invalid := errors.New("profile ACL inherits permissions")
	for _, tc := range []struct {
		name       string
		elevated   bool
		validation error
		prompt     bool
		wantErr    error
	}{
		{"protected", false, nil, true, nil},
		{"protected but unreadable", false, denied, true, nil},
		{"ordinary legacy profile", false, invalid, false, nil},
		{"approved", true, nil, false, nil},
		{"denied after approval", true, denied, false, denied},
		{"untrusted after approval", true, invalid, false, invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt, err := desktopApproval(tc.elevated, tc.validation)
			if prompt != tc.prompt || !errors.Is(err, tc.wantErr) {
				t.Fatalf("prompt=%t err=%v", prompt, err)
			}
		})
	}
}
