package update

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

// Exercise the production pair swap, health check and rollback using two real
// signed releases. Everything including configuration is confined to TempDir.
func TestRecentDesktopUpgrades(t *testing.T) {
	build := os.Getenv("SOVREL_TEST_UPGRADE_DIR")
	if build == "" {
		t.Skip("requires candidate CLI and GUI")
	}
	ctx := t.Context()
	client := NewClient()
	cache := os.Getenv("SOVREL_TEST_UPGRADE_CACHE")
	metadata := os.Getenv("SOVREL_TEST_UPGRADE_METADATA")
	if cache != "" {
		metadata = cache
	}
	if metadata != "" {
		server := httptest.NewServer(http.FileServer(http.Dir(metadata)))
		defer server.Close()
		client.PreviewURL, client.LatestURL = server.URL+"/releases.json", server.URL+"/latest"
		if cache != "" {
			client.ReleaseURL = server.URL
		}
	}
	byTag := strings.TrimSuffix(client.LatestURL, "latest") + "tags/"
	data, err := client.fetch(ctx, client.PreviewURL, 8<<20)
	if err != nil {
		t.Fatal(err)
	}
	var releases []releaseMetadata
	if err = json.Unmarshal(data, &releases); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	for range 2 {
		release := chooseRelease(releases, releaseOrder{}, "stable")
		if release.Tag == "" {
			t.Fatal("need two stable releases")
		}
		for i, r := range releases {
			if r.Tag == release.Tag {
				releases[i].Draft = true
			}
		}
		t.Run(release.Tag, func(t *testing.T) {
			dir := t.TempDir()
			path := func(name string) string { return filepath.Join(dir, name) }
			client.LatestURL = byTag + release.Tag
			candidate, err := client.CheckForPlatform(ctx, "0.0.0", runtime.GOOS, runtime.GOARCH)
			if err != nil || candidate == nil || candidate.Tag != release.Tag {
				t.Fatal("release metadata", err)
			}
			archive, err := client.DownloadVerified(ctx, candidate, dir)
			if err != nil {
				t.Fatal(err)
			}
			old := DesktopTargets{CLI: path("sovrel" + ext), GUI: path("sovrel-gui" + ext)}
			files, err := extractDesktop(archive, old)
			if err != nil {
				t.Fatal(err)
			}
			for src, target := range map[string]string{files.CLI: old.CLI, files.GUI: old.GUI} {
				if err = os.Rename(src, target); err != nil {
					t.Fatal(err)
				}
			}
			if err = checkDesktopPair(ctx, old, release.Tag); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(ctx, old.CLI, append([]string{"--config", path("config.yaml")}, args...)...)
				out, err := cmd.Output()
				if err != nil {
					if e, ok := err.(*exec.ExitError); ok {
						t.Log(string(e.Stderr))
					}
					t.Fatal(args, err)
				}
				return string(out)
			}
			run("keygen", "--private", path("private"), "--public", path("public"))
			if err = os.Mkdir(path("source"), 0700); err != nil {
				t.Fatal(err)
			}
			config, err := json.Marshal(map[string]any{"host": "upgrade", "repository": map[string]string{"local_path": path("repo")}, "cache_dir": path("cache"), "local_vault": path("vault"), "recovery_public_key": path("public"), "secret_file": path("secret"), "secret_mode": "phrase", "backups": []map[string]string{{"name": "test", "alias": "docs", "path": path("source")}}})
			if err != nil {
				t.Fatal(err)
			}
			for name, value := range map[string][]byte{"config.yaml": config, "secret": []byte("Temporary isolated upgrade test passphrase"), "source/file": []byte(release.Tag)} {
				if err = os.WriteFile(path(name), value, 0600); err != nil {
					t.Fatal(err)
				}
				if err = privatefile.Restrict(path(name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			run("init")
			run("backup", "--all")
			id := strings.Fields(run("snapshots"))[0]
			next := DesktopTargets{CLI: path("new-cli" + ext), GUI: path("new-gui" + ext)}
			for name, target := range map[string]string{"sovrel": next.CLI, "sovrel-gui": next.GUI} {
				body, err := os.ReadFile(filepath.Join(build, name+ext))
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(target, body, 0755); err != nil {
					t.Fatal(err)
				}
			}
			version, err := executableVersion(ctx, next.CLI)
			if err != nil {
				t.Fatal(err)
			}
			if err = replaceDesktopPair(ctx, old, next, version); err != nil {
				t.Fatal(err)
			}
			run("verify", "--full", "--restore-drill")
			restore := func(name string) {
				t.Helper()
				run("restore", id, "--to", path(name))
				restored, err := os.ReadFile(path(name + "/docs/file"))
				if err != nil || sha256.Sum256(restored) != sha256.Sum256([]byte(release.Tag)) {
					t.Fatal("restore SHA-256 mismatch", name, err)
				}
			}
			restore("restored")
			// A full check alone would conceal an unreadable local ledger.
			// Force the candidate to checkpoint a large, in-progress cycle.
			n := checkpointUpgradeLedger(t, dir, id, run)
			if !strings.Contains(run("status"), fmt.Sprintf("cycle_verified_packs=%d", n)) {
				t.Fatal("candidate lost verification progress")
			}
			if version, err = RollbackDesktopPair(ctx, old); err != nil || version != release.Tag {
				t.Fatal("rollback", version, err)
			}
			status := run("status")
			if strings.Contains(status, "last_complete_verification=never") {
				t.Fatal("rollback lost the last complete verification")
			}
			run("verify")
			restore("restored-rollback")
			run("verify", "--full")
		})
	}
}

// Feed the candidate a sealed checkpoint from an early build that compressed
// the entire JSON. A normal check on the same UTC day must preserve the set of
// verified packs and rewrite the ledger in a rollback-readable representation.
func checkpointUpgradeLedger(t *testing.T, dir, id string, run func(...string) string) int {
	t.Helper()
	v, err := vault.Load(filepath.Join(dir, "vault"), filepath.Join(dir, "secret"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "cache", v.Fingerprint(), "verification-"+v.ID("local/cache", nil)+".bin")
	const domain = "local/verification-cycle/v1"
	count := 20000
	if os.Getenv("SOVREL_LARGE_TEST") == "1" {
		count = 950000 // The uncompressed set exceeds the v1 64 MiB limit.
	}
	for range 2 { // An upgrade test may straddle UTC midnight.
		now := time.Now().UTC()
		var buf bytes.Buffer
		z := gzip.NewWriter(&buf)
		fmt.Fprintf(z, `{"days":30,"committed":{%q:true},"start":%q,"last_complete":%q,"last_run":%q,"checked":{`,
			id, now.Format(time.RFC3339), now.Add(-24*time.Hour).Format(time.RFC3339), now.Format(time.DateOnly))
		for i := range count {
			if i != 0 {
				z.Write([]byte(","))
			}
			fmt.Fprintf(z, `"%064x":true`, i)
		}
		if _, err := z.Write([]byte("}}")); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := v.Seal(domain, buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
		run("verify")
		if now.Format(time.DateOnly) == time.Now().UTC().Format(time.DateOnly) {
			return count
		}
	}
	t.Fatal("unstable test clock")
	return 0
}
