//go:build linux

package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareLinuxDesktopIdentity(t *testing.T) {
	root := t.TempDir()
	layout := setupLayout{
		admin:  filepath.Join(root, "data"),
		kit:    filepath.Join(root, "offline-kit"),
		public: filepath.Join(root, "data", "recovery-public.json"),
		vault:  filepath.Join(root, "data", "vault.json"),
	}
	if err := prepareLinuxDesktopIdentity(layout); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(layout.kit, "private.json")
	info, err := os.Stat(private)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("private key mode %o", info.Mode().Perm())
	}
	first, err := os.ReadFile(private)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{layout.kit, layout.admin} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0700 {
			t.Fatalf("directory %s mode %o", name, info.Mode().Perm())
		}
	}
	if err := prepareLinuxDesktopIdentity(layout); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(private)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("repeated setup replaced the offline recovery key")
	}
	if err := os.WriteFile(layout.public, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareLinuxDesktopIdentity(layout); err == nil {
		t.Fatal("mismatched installed public key was accepted")
	}
}
