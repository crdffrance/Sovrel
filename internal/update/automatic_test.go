package update

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutomaticUpdatePolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-policy")
	if policy, err := readAutomaticPolicy(path); err != nil || policy != "" {
		t.Fatalf("missing policy: %q, %v", policy, err)
	}
	for _, policy := range []string{"stable", "preview", "off"} {
		if err := os.WriteFile(path, []byte(policy+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := readAutomaticPolicy(path); err != nil || got != policy {
			t.Fatalf("readAutomaticPolicy: %q, %v, want %q", got, err, policy)
		}
	}
	for _, invalid := range []string{"", "stable\npreview", "https://example.com", strings.Repeat("x", 17)} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readAutomaticPolicy(path); err == nil {
			t.Fatalf("accepted invalid policy %q", invalid)
		}
	}
}

func TestMissingDesktopLibraryRequiresLoaderError(t *testing.T) {
	missing := []byte("sovrel-gui: error while loading shared libraries: libGL.so.1: cannot open shared object file: No such file or directory")
	if !missingDesktopLibrary(127, missing) {
		t.Fatal("expected a missing desktop library")
	}
	if missingDesktopLibrary(1, missing) || missingDesktopLibrary(127, []byte("application returned an error")) {
		t.Fatal("an unrelated failure must fail the executable health check")
	}
	if err := checkLinuxDesktopBuild(os.Args[0]); err == nil {
		t.Fatal("accepted a binary from outside the Sovrel desktop package")
	}
}
