package update

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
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
			run("restore", id, "--to", path("restored"))
			restored, err := os.ReadFile(path("restored/docs/file"))
			if err != nil || string(restored) != release.Tag {
				t.Fatal("restore after upgrade", err)
			}
			if version, err = RollbackDesktopPair(ctx, old); err != nil || version != release.Tag {
				t.Fatal("rollback", version, err)
			}
			run("verify", "--full")
		})
	}
}
