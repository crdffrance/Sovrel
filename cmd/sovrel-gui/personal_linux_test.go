package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemovePersonalDataAt(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, ".config")
	t.Setenv("XDG_CONFIG_HOME", config)
	data := filepath.Join(home, ".local", "share", "sovrel")
	kit := filepath.Join(home, "Sovrel-Recovery-Kit")
	startup := filepath.Join(config, "autostart", "sovrel.desktop")
	for _, dir := range []string{data, kit, filepath.Dir(startup)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(data, "secret"), filepath.Join(kit, "private.json")} {
		if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(startup, []byte("[Desktop Entry]\nName=Sovrel\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := removePersonalDataAt(home); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{data, kit, startup} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("retained %s: %v", path, err)
		}
	}
}

func TestRemovePersonalDataRejectsSymlink(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".local")); err != nil {
		t.Fatal(err)
	}
	if err := removePersonalDataAt(home); err == nil {
		t.Fatal("accepted symlink into another directory")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal(err)
	}
}
