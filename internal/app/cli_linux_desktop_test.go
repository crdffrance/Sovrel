//go:build linux

package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxCLISelectsPersonalDesktopConfiguration(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("personal configuration is selected for non-root users")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SOVREL_CONFIG", "")
	config := filepath.Join(home, ".local", "share", "sovrel", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("host: test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := DefaultConfigPath(); got != config {
		t.Fatalf("default config = %q, want %q", got, config)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "other"), config); err != nil {
		t.Fatal(err)
	}
	if got := DefaultConfigPath(); got == config {
		t.Fatal("selected a symbolic link as personal configuration")
	}
}
