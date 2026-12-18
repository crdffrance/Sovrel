package app

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
)

// Exercise the actual binary from each package, including its argument parsing,
// file permissions and exit codes. Never use an existing profile or repository.
func TestPackagedRecovery(t *testing.T) {
	binary := os.Getenv("SOVREL_TEST_MATRIX_CLI")
	if binary == "" {
		t.Skip("set SOVREL_TEST_MATRIX_CLI to the packaged executable")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("expected an absolute executable path")
	}
	for _, cipher := range []string{"aes-256-gcm", "xchacha20-poly1305", "off"} {
		t.Run(cipher, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			dir, err := filepath.EvalSymlinks(t.TempDir())
			must(err)
			path := func(name string) string { return filepath.Join(dir, name) }
			must(privatefile.Restrict(dir, 0700))
			for _, name := range []string{"source", "repo"} {
				must(os.Mkdir(path(name), 0700))
				must(privatefile.Restrict(path(name), 0700))
			}
			write := func(name string, b []byte) {
				t.Helper()
				must(os.WriteFile(path(name), b, 0600))
				must(privatefile.Restrict(path(name), 0600))
			}
			read := func(name string) []byte {
				t.Helper()
				b, err := os.ReadFile(path(name))
				must(err)
				return b
			}
			run := func(wantFailure bool, args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), binary, args...)
				cmd.Dir = dir
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				if wantFailure {
					if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || strings.Contains(stderr.String(), "panic:") {
						t.Fatalf("%v: expected CLI rejection, got %v: %s", args, err, stderr.String())
					}
				} else if err != nil {
					t.Fatalf("%v: %v: %s", args, err, stderr.String())
				}
				return stdout.String() + stderr.String()
			}
			cli := func(args ...string) string {
				t.Helper()
				return run(false, append([]string{"--config", path("config.yaml")}, args...)...)
			}
			run(false, "keygen", "--private", path("private.json"), "--public", path("public.json"))
			write("secret", []byte("Disposable testing phrase for this repository only\n"))
			profile := map[string]any{
				"host": "packaged-test", "repository": map[string]string{"local_path": path("repo")},
				"cache_dir": path("cache"), "local_vault": path("vault"), "secret_file": path("secret"), "secret_mode": "phrase",
				"recovery_public_key": path("public.json"), "encryption": cipher, "compression": "off",
				"backups": []map[string]string{{"name": "source", "path": path("source")}},
			}
			b, err := json.Marshal(profile)
			must(err)
			write("config.yaml", b)
			_, fp, _ := strings.Cut(cli("init"), "repository fingerprint: ")
			fp = strings.TrimSpace(strings.SplitN(fp, "\n", 2)[0])
			if len(fp) != 64 {
				t.Fatal("missing recovery fingerprint")
			}
			data := make([]byte, 2<<20)
			_, err = rand.Read(data)
			must(err)
			const file = "Résumé & 東京.bin"
			write("source/"+file, data)
			write("source/removed", nil)
			write("source/note", []byte("one"))
			cli("backup", "--all", "--dry-run")
			if before := strings.TrimSpace(cli("snapshots")); before != "" {
				t.Fatalf("dry run unexpectedly listed snapshots: %s", before)
			}
			cli("backup", "--all")
			points := strings.Fields(cli("snapshots"))
			if len(points) == 0 || len(points[0]) != 64 {
				t.Fatal("expected one new snapshot after dry run")
			}
			first := points[0]
			must(os.Remove(path("source/removed")))
			write("source/note", []byte("two"))
			write("source/added", nil)
			cli("backup", "--all")
			cli("verify", "--full", "--restore-drill")
			cli("prune", "--dry-run")
			check := func(root, note, empty string) {
				t.Helper()
				prefix := root + "/source/"
				entries, err := os.ReadDir(path(prefix))
				must(err)
				if len(entries) != 3 || !bytes.Equal(read(prefix+file), data) || string(read(prefix+"note")) != note || len(read(prefix+empty)) != 0 {
					t.Fatal("restored tree differs from " + root)
				}
			}
			cli("restore", "latest", "--to", path("latest"))
			check("latest", "two", "added")
			// Lose the local secret, vault and cache. The kit must recover the first
			// version without an encryption setting in the rescue configuration.
			must(os.Remove(path("secret")))
			must(os.Remove(path("vault")))
			b, err = json.Marshal(map[string]any{"host": "rescue", "repository": profile["repository"], "cache_dir": path("new-cache")})
			must(err)
			write("rescue.yaml", b)
			rescue := func(fail bool, fingerprint string, args ...string) string {
				t.Helper()
				return run(fail, append([]string{"--config", path("rescue.yaml"), "--identity", path("private.json"), "--fingerprint", fingerprint}, args...)...)
			}
			if !strings.Contains(rescue(true, strings.Repeat("0", 64), "snapshots"), "fingerprint mismatch") {
				t.Fatal("wrong fingerprint was not diagnosed")
			}
			rescue(false, fp, "restore", first, "--to", path("old"))
			check("old", "one", "removed")
			// Damage a real data object, not the manifest. A warm cache must not
			// conceal corruption during full verification or recovery.
			var object string
			var size int64
			must(filepath.WalkDir(path("repo"), func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Type().IsRegular() {
					info, err := d.Info()
					if err != nil {
						return err
					}
					if info.Size() > size {
						object = p
						size = info.Size()
					}
				}
				return nil
			}))
			if size < 128<<10 {
				t.Fatal("missing content object")
			}
			original, err := os.ReadFile(object)
			must(err)
			// With compression off, a plaintext pack contains a slice of the source.
			visible := false
			for i := 0; i+64 <= len(data); i += 32 << 10 {
				if bytes.Contains(original, data[i:i+64]) {
					visible = true
					break
				}
			}
			if visible != (cipher == "off") {
				t.Fatal("data visibility does not match the selected cipher")
			}
			damaged := bytes.Clone(original)
			damaged[len(damaged)/2] ^= 1
			must(os.WriteFile(object, damaged, 0600))
			rescue(true, fp, "verify", "--full")
			rescue(true, fp, "restore", first, "--to", path("damaged"))
			must(os.WriteFile(object, original, 0600))
			rescue(false, fp, "verify", "--full")
		})
	}
}
