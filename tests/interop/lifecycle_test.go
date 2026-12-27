package interop

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
)

// Run the versioned folder lifecycle without a shell or script policy changes.
// All writes (including retention cleanup) target a new temporary repository.
func TestFolderLifecycle(t *testing.T) {
	if *candidate == "" {
		t.Skip("requires -candidate")
	}
	if !filepath.IsAbs(*candidate) {
		t.Fatal("expected absolute CLI path")
	}
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"source", "extra", "repo"} {
		check(os.Mkdir(path(name), 0700))
	}
	config, err := json.Marshal(map[string]any{
		"host": "lifecycle", "repository": map[string]string{"local_path": path("repo"), "prefix": "test/lifecycle"},
		"cache_dir": path("cache"), "local_vault": path("vault"), "secret_file": path("secret"), "secret_mode": "phrase",
		"recovery_public_key": path("public"), "encryption": "xchacha20-poly1305", "retention_days": 30,
		"backups": []map[string]string{{"name": "source", "path": path("source")}},
	})
	check(err)
	for name, data := range map[string][]byte{"config.yaml": config, "secret": []byte(rand.Text() + rand.Text())} {
		check(os.WriteFile(path(name), data, 0600))
		check(privatefile.Restrict(path(name), 0600))
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), *candidate, append([]string{"--config", path("config.yaml")}, args...)...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			if e, ok := err.(*exec.ExitError); ok {
				t.Logf("%s", e.Stderr)
			}
			t.Fatalf("%v: %v", args, err)
		}
		return string(out)
	}
	match := func(name, expected string) {
		t.Helper()
		b, err := os.ReadFile(path(name))
		check(err)
		if string(b) != expected {
			t.Fatalf("incorrect contents of %s", name)
		}
	}
	check(os.WriteFile(path("source/sample.txt"), []byte("original"), 0600))
	check(os.WriteFile(path("extra/extra.txt"), []byte("additional"), 0600))
	run("keygen", "--private", path("private"), "--public", path("public"))
	run("init")
	run("backup", "--all", "--dry-run")
	run("backup", "--all")
	first, _, ok := strings.Cut(run("snapshots"), "\t")
	if !ok || first == "" {
		t.Fatal("missing snapshot")
	}
	run("verify", "--full")
	check(os.WriteFile(path("source/sample.txt"), []byte("revised"), 0600))
	run("backup", "files", "--path", path("extra"), "--name", "extra", "--configure")
	run("backup", "--all")
	for _, name := range []string{"source", "extra"} {
		run("restore", "files", "--name", name, "--path", path(name+"-restore"), "--latest")
	}
	match("source-restore/source/sample.txt", "revised")
	match("extra-restore/extra/extra.txt", "additional")
	run("prune", "--dry-run")
	run("verify", "--full")
	run("prune", "--apply")
	run("verify", "--full")
	run("restore", first, "--to", path("earlier"))
	match("earlier/source/sample.txt", "original")
	run("status")
	run("agent", "status")
	run("delete", "files", "--name", "extra")
	for _, line := range strings.Split(run("backup", "list"), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "extra" {
			t.Fatal("removed source still configured")
		}
	}
}
