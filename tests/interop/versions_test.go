// Package interop runs the two actual binaries against one private local
// repository per profile. No installed agent or repository is required.
package interop

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
)

var previous = flag.String("previous", "", "absolute path of previous Sovrel CLI")
var candidate = flag.String("candidate", "", "absolute path of candidate Sovrel CLI")

func TestCrossVersion(t *testing.T) {
	if *previous == "" && *candidate == "" {
		t.Skip("requires -previous and -candidate binaries")
	}
	for _, bin := range []string{*previous, *candidate} {
		if !filepath.IsAbs(bin) {
			t.Fatal("expected an absolute binary path")
		}
	}
	for _, profile := range []string{"aes-256-gcm", "xchacha20-poly1305", "off"} {
		t.Run(profile, func(t *testing.T) {
			work := t.TempDir()
			path := func(name string) string { return filepath.Join(work, name) }
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range []string{"source", "repo"} {
				check(os.Mkdir(path(dir), 0700))
			}
			config := path("config.yaml")
			run := func(bin string, args ...string) []byte {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), bin, args...)
				cmd.Dir = work
				var log bytes.Buffer
				cmd.Stderr = &log
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%s %v failed: %v %s", filepath.Base(bin), args, err, log.String())
				}
				return out
			}
			do := func(bin string, args ...string) []byte {
				t.Helper()
				return run(bin, append([]string{"--config", config}, args...)...)
			}
			run(*previous, "keygen", "--private", path("private"), "--public", path("public"))
			cfg, err := json.Marshal(map[string]any{
				"host": "interop", "repository": map[string]string{"local_path": path("repo"), "prefix": "interop"},
				"cache_dir": path("cache"), "local_vault": path("vault"), "secret_file": path("secret"), "secret_mode": "phrase",
				"recovery_public_key": path("public"), "encryption": profile,
				"backups": []any{map[string]string{"name": "source", "path": path("source")}},
			})
			check(err)
			for file, data := range map[string][]byte{config: cfg, path("secret"): []byte(rand.Text() + rand.Text())} {
				check(os.WriteFile(file, data, 0600))
				check(privatefile.Restrict(file, 0600))
			}
			expected := map[string][32]byte{}
			write := func(name string, raw []byte) {
				check(os.WriteFile(filepath.Join(path("source"), name), raw, 0600))
				expected[name] = sha256.Sum256(raw)
			}
			for i := range 300 {
				write(fmt.Sprintf("test-%04d.txt", i), []byte(fmt.Sprint(i)))
			}
			const special = "données  résumé-冬.csv"
			write(special, []byte("original"))
			large := make([]byte, 34<<20)
			_, err = rand.Read(large)
			check(err)
			write("large", large)
			do(*previous, "init")
			round := func(writer, reader, stage string) {
				t.Helper()
				data := do(writer, "backup", "--all", "--workers", "4")
				var res struct{ Snapshot string }
				for _, line := range bytes.Split(data, []byte{'\n'}) {
					if bytes.HasPrefix(line, []byte("{")) {
						check(json.Unmarshal(line, &res))
					}
				}
				if len(res.Snapshot) != 64 {
					t.Fatal("missing snapshot")
				}
				do(reader, "verify", "--full", "--restore-drill")
				dest := path(stage)
				do(reader, "restore", res.Snapshot, "--to", dest)
				dir := filepath.Join(dest, "source")
				entries, err := os.ReadDir(dir)
				check(err)
				if len(entries) != len(expected) {
					t.Fatal("entry count mismatch")
				}
				for _, entry := range entries {
					want, ok := expected[entry.Name()]
					if !ok || !entry.Type().IsRegular() {
						t.Fatal("unexpected restored name or type")
					}
					in, err := os.Open(filepath.Join(dir, entry.Name()))
					check(err)
					h := sha256.New()
					_, err = io.Copy(h, in)
					check(in.Close())
					check(err)
					if !bytes.Equal(h.Sum(nil), want[:]) {
						t.Fatal("restored bytes differ", entry.Name())
					}
				}
				t.Logf("%s -> %s: %d files verified", strings.TrimSpace(string(run(writer, "version"))), strings.TrimSpace(string(run(reader, "version"))), len(entries))
			}
			round(*previous, *candidate, "forward")
			write(special, []byte("changed"))
			large[len(large)/2] ^= 1
			write("large", large)
			round(*candidate, *previous, "reverse")
		})
	}
}
