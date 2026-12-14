//go:build linux

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxSystemConfigRequiresRootControlledPath(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned fixture")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("host: test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedConfigFileAt(path, path); err != nil {
		t.Fatalf("protected config rejected: %v", err)
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedConfigFileAt(path, path); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("writable config accepted: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedConfigFileAt(path, path); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("config in writable parent accepted: %v", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", path); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedConfigFileAt(path, path); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("symlinked config accepted: %v", err)
	}
}

func TestLinuxArbitraryConfigKeepsExistingPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("host: test\nrepository:\n  local_path: /tmp/sovrel-test\ncache_dir: /tmp/sovrel-test-cache\n"), 0666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivilegedConfigFile(path); err != nil {
		t.Fatalf("non-system config rejected: %v", err)
	}
}

func TestLinuxSystemConfigPath(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/etc/sovrel/config.yaml", true},
		{"/etc/sovrel/plans/documents/config.yaml", true},
		{"/etc/sovrel/plans/job-2/config.yaml", true},
		{"/etc/sovrel/plans/../config.yaml", true},
		{"/etc/sovrel/plans/default/config.yaml", false},
		{"/etc/sovrel/plans/documents/other.yaml", false},
		{"/etc/sovrel/plans/documents/sub/config.yaml", false},
		{"/tmp/config.yaml", false},
	} {
		if got := linuxSystemConfigPath(tc.path); got != tc.want {
			t.Errorf("linuxSystemConfigPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
