package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/privatefile"
)

// Exercise the actual CLI with a process kill, so deferred cleanup cannot run.
// Use a private synthetic repository. No concurrent writers or production locks.
func TestRestoreProcessDeath(t *testing.T) {
	binary := os.Getenv("SOVREL_TEST_RESTORE_CLI")
	if binary == "" {
		t.Skip("set SOVREL_TEST_RESTORE_CLI to the candidate executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	must(privatefile.Restrict(root, 0700))
	at := func(name string) string { return filepath.Join(root, name) }
	cfg := at("config.yaml")
	source := at("source")
	must(os.Mkdir(source, 0700))
	write := func(name, contents string) {
		t.Helper()
		must(os.WriteFile(name, []byte(contents), 0600))
		must(privatefile.Restrict(name, 0600))
	}
	write(at("secret"), "Disposable passphrase "+rand.Text()+"\n")
	write(cfg, fmt.Sprintf("host: restore-test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nsecret_mode: phrase\nrecovery_public_key: %q\nencryption: xchacha20-poly1305\nbackups:\n  - name: source\n    path: %q\n", at("repo"), at("cache"), at("vault"), at("secret"), at("public"), source))
	command := func(args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, binary, append([]string{"--config", cfg}, args...)...)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := command(args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr.String())
		}
		return string(out)
	}
	newest := func() string {
		t.Helper()
		fields := strings.Fields(run("snapshots"))
		if len(fields) == 0 || len(fields[0]) != 64 {
			t.Fatal("missing snapshot")
		}
		return fields[0]
	}
	run("keygen", "--private", at("private"), "--public", at("public"))
	run("init")
	name := "Données #1.bin"
	original := filepath.Join(source, name)
	f, err := os.Create(original)
	must(err)
	const sampleSize = 64 << 20
	want := sha256.New()
	_, err = io.CopyN(io.MultiWriter(f, want), rand.Reader, sampleSize)
	must(f.Close())
	must(err)
	run("backup", "--all")
	first := newest()
	dest := at("recovered")
	folder := filepath.Join(dest, "source")
	restored := filepath.Join(folder, name)
	marker := filepath.Join(dest, ".sovrel-restore-v1")
	args := []string{"--read-only", "--phrase-file", at("secret"), "restore", "latest", "--to", dest, "--workers", "1"}
	child := command(args...)
	var log bytes.Buffer
	child.Stderr = &log
	must(child.Start())
	// Keep polling local directory entries rather than relying on progress
	// sampling or the speed of the runner's storage.
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
wait:
	for {
		select {
		case err := <-done:
			t.Fatalf("restore exited before interruption: %v\n%s", err, log.String())
		case <-ticker.C:
			entries, _ := os.ReadDir(folder)
			for _, entry := range entries {
				if !strings.HasPrefix(entry.Name(), ".sovrel-") {
					continue
				}
				// NTFS can cache an old length in the directory until close.
				// Ask the open file for the current length.
				file := filepath.Join(folder, entry.Name())
				partial, err := os.Open(file)
				if err != nil {
					continue
				}
				st, err := partial.Stat()
				partial.Close()
				if err == nil && st.Size() >= 8<<20 && st.Size() < sampleSize {
					killErr := child.Process.Kill()
					waitErr := <-done
					must(killErr)
					if waitErr == nil {
						t.Fatal("child was not interrupted")
					}
					saved, err := os.Stat(file)
					must(err)
					if saved.Size() < 8<<20 || saved.Size() >= sampleSize {
						t.Fatal("child did not stop in the middle of the file")
					}
					t.Logf("interrupted after %d bytes", saved.Size())
					break wait
				}
			}
		}
	}
	if _, err := os.Stat(restored); !os.IsNotExist(err) {
		t.Fatal("published incomplete file")
	}
	tag, err := os.ReadFile(marker)
	must(err)
	if len(tag) != 128 || string(tag[:64]) != first {
		t.Fatal("missing or wrong snapshot marker")
	}
	write(original, "later version")
	run("backup", "--all")
	if newest() == first {
		t.Fatal("expected a newer snapshot")
	}
	resume := command(args...)
	resumed, err := resume.CombinedOutput()
	if err != nil || !bytes.Contains(resumed, []byte(PhaseRestoreCheck)) || bytes.Contains(resumed, []byte("WARN[")) {
		t.Fatalf("unexpected resume status: %v\n%s", err, resumed)
	}
	got := sha256.New()
	out, err := os.Open(restored)
	must(err)
	_, err = io.Copy(got, out)
	must(out.Close())
	must(err)
	if !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatal("resumed file does not match the first backup")
	}
	data, err := os.ReadFile(original)
	must(err)
	if string(data) != "later version" {
		t.Fatal("source changed")
	}
	for dir, only := range map[string]string{dest: "source", folder: name} {
		entries, err := os.ReadDir(dir)
		must(err)
		if len(entries) != 1 || entries[0].Name() != only {
			t.Fatalf("unexpected files in %q: %v", dir, entries)
		}
	}
	run("verify", "--full", "--restore-drill")
}
