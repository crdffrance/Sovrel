package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
)

// Exercise the real CLI entry point against an explicitly supplied S3 test
// bucket. All objects created and cleaned up belong to a fresh random prefix.
func TestS3Recovery(t *testing.T) {
	bucket := os.Getenv("SOVREL_TEST_S3_BUCKET")
	if bucket == "" {
		t.Skip("set SOVREL_TEST_S3_BUCKET to an isolated test bucket")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	remote := store.Config{Bucket: bucket, Region: os.Getenv("AWS_REGION"), Endpoint: os.Getenv("SOVREL_TEST_S3_ENDPOINT"), Prefix: "sovrel-integration/" + hex.EncodeToString(nonce[:]), PathStyle: true}
	// Exercise a lost network connection in front of the real, disposable
	// server. Keep the signed Host unchanged when forwarding requests.
	if os.Getenv("SOVREL_TEST_S3_DISCONNECT") == "1" {
		target, err := url.Parse(remote.Endpoint)
		if err != nil || target.Hostname() != "127.0.0.1" {
			t.Fatal("disconnect fixture requires local S3")
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		var cut atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PUT" && strings.Contains(r.URL.Path, "/packs/") && cut.CompareAndSwap(false, true) {
				conn, _, e := w.(http.Hijacker).Hijack()
				if e != nil {
					t.Error(e)
					return
				}
				conn.Close()
				return
			}
			proxy.ServeHTTP(w, r)
		}))
		t.Cleanup(func() {
			server.Close()
			if !cut.Load() {
				t.Error("S3 disconnect was not exercised")
			}
		})
		remote.Endpoint = server.URL
	}
	s, err := store.New(ctx, remote)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		keys, e := s.List(ctx, "")
		if e != nil {
			t.Error(e)
			return
		}
		for _, key := range keys {
			if e = s.Delete(ctx, key); e != nil {
				t.Error(e)
			}
		}
	})
	run := func(args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		err := Run(ctx, args, &stdout, &stderr)
		if err != nil {
			return "", fmt.Errorf("%w: %s", err, stderr.String())
		}
		return stdout.String(), nil
	}
	mustRun := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	private, public := filepath.Join(tmp, "offline"), filepath.Join(tmp, "public")
	mustRun("keygen", "--private", private, "--public", public)
	source := filepath.Join(tmp, "source")
	if err = os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte("incremental backup canary\n"), 1024)
	if err = os.WriteFile(filepath.Join(source, "note"), content, 0640); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(tmp, "secret")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err = privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	writeConfig := func(file string, cfg map[string]any) {
		t.Helper()
		data, e := json.Marshal(cfg)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(file, data, 0600); e != nil {
			t.Fatal(e)
		}
		if e = privatefile.Restrict(file, 0600); e != nil {
			t.Fatal(e)
		}
	}
	repo := map[string]any{"bucket": remote.Bucket, "region": remote.Region, "prefix": remote.Prefix, "endpoint": remote.Endpoint, "path_style": true}
	file := filepath.Join(tmp, "backup.yaml")
	writeConfig(file, map[string]any{"host": "source", "adaptive_workers": true, "cache_dir": filepath.Join(tmp, "cache"), "repository": repo, "local_vault": filepath.Join(tmp, "binding"), "secret_file": secret, "recovery_public_key": public, "backups": []any{map[string]any{"name": "docs", "path": source, "alias": "docs"}}})
	initOut := mustRun("--config", file, "init")
	fp := strings.TrimPrefix(strings.SplitN(initOut, "\n", 2)[0], "repository fingerprint: ")
	if err := ReconnectDesktopDestination(ctx, file, DesktopDestinationCredentials{Kind: "s3", Username: os.Getenv("AWS_ACCESS_KEY_ID"), Password: os.Getenv("AWS_SECRET_ACCESS_KEY")}); err != nil {
		t.Fatalf("reconnect original S3 repository: %v", err)
	}
	decodeBackup := func(output string) struct {
		Snapshot string
		Stats    model.Stats
	} {
		t.Helper()
		var report struct {
			Snapshot string
			Stats    model.Stats
		}
		if err := json.Unmarshal([]byte(strings.SplitN(output, "\n", 2)[0]), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	first := decodeBackup(mustRun("--config", file, "backup", "files", "--path", source))
	second := mustRun("--config", file, "backup", "files", "--name", "docs")
	report := decodeBackup(second)
	if report.Stats.UploadedBytes != 0 || report.Stats.ReusedBytes != int64(len(content)) {
		t.Fatalf("warm run did not reuse all content: %+v", report.Stats)
	}
	if report.Stats.ReadBytes != 0 {
		t.Fatalf("warm run reread source content: %d bytes", report.Stats.ReadBytes)
	}
	updated := bytes.Repeat([]byte("changed S3 backup canary\n"), 2048)
	if err := os.WriteFile(filepath.Join(source, "note"), updated, 0640); err != nil {
		t.Fatal(err)
	}
	third := decodeBackup(mustRun("--config", file, "backup", "files", "--path", source))
	if third.Snapshot == first.Snapshot || third.Stats.UploadedBytes == 0 {
		t.Fatal("changed content did not create an uploaded generation")
	}
	mustRun("--config", file, "verify", "--restore-test")
	mustRun("--config", file, "verify", "--restore-drill")
	verifyCache := filepath.Join(tmp, "cache", fp)
	metadataFiles, err := filepath.Glob(filepath.Join(verifyCache, "s3-metadata-*.bin"))
	if err != nil || len(metadataFiles) != 1 {
		t.Fatalf("the S3 backend did not supply reusable object revisions: %v, %v", metadataFiles, err)
	}
	sentinel, err := os.Stat(metadataFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	mustRun("--config", file, "verify")
	warm, err := os.Stat(metadataFiles[0])
	if err != nil || !warm.ModTime().Equal(sentinel.ModTime()) {
		t.Fatalf("unchanged S3 metadata was rewritten on a warm check: %v", err)
	}
	blank := filepath.Join(tmp, "recovery.yaml")
	writeConfig(blank, map[string]any{"host": "rescue", "cache_dir": filepath.Join(tmp, "blank-cache"), "repository": repo})
	rescue := []string{"--config", blank, "--identity", private, "--fingerprint", fp}
	mustRun(append(rescue, "verify", "--full")...)
	for _, generation := range []struct {
		id      string
		content []byte
	}{
		{first.Snapshot, content},
		{third.Snapshot, updated},
	} {
		dest := filepath.Join(tmp, "restored-"+generation.id)
		mustRun(append(rescue, "restore", "files", "--snapshot", generation.id, "--path", dest)...)
		got, err := os.ReadFile(filepath.Join(dest, "docs", "note"))
		if err != nil || sha256.Sum256(generation.content) != sha256.Sum256(got) {
			t.Fatal("restore did not match snapshot", generation.id, err)
		}
	}
	packs, err := s.List(ctx, "packs/")
	if err != nil || len(packs) < 2 {
		t.Fatal("expected packs from both generations", err)
	}
	original, err := s.Get(ctx, packs[0])
	if err != nil {
		t.Fatal(err)
	}
	toggle := bytes.Clone(original)
	toggle[len(toggle)-1] ^= 1
	cas := s.(store.CASStore)
	if err = cas.Replace(ctx, packs[0], original, toggle); err != nil {
		t.Fatal(err)
	}
	if _, err = run(append(rescue, "verify", "--full")...); err == nil {
		t.Fatal("object corruption passed verification")
	}
	if _, err = run("--config", file, "prune", "--apply"); err == nil {
		t.Fatal("prune ignored corruption")
	}
	if err = cas.Replace(ctx, packs[0], toggle, original); err != nil {
		t.Fatal(err)
	}
	mustRun(append(rescue, "verify", "--full")...)
	mustRun("--config", file, "prune", "--dry-run")

	// A non-privileged, synthetic SQL client supplies enough incompressible
	// data for several concurrent packs. The real database runs separately
	// in the isolated SQL integration test.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		stream := make([]byte, 48<<20)
		if _, err := rand.Read(stream); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(tmp, "fixture.dump")
		if err := os.WriteFile(path, stream, 0600); err != nil {
			t.Fatal(err)
		}
		for name, script := range map[string]string{"mariadb": "exit 0", "mariadb-dump": "cat \"$SOVREL_TEST_SQL_DUMP\""} {
			if err := os.WriteFile(filepath.Join(tmp, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("SOVREL_TEST_SQL_DUMP", path)
		t.Setenv("PATH", tmp+string(os.PathListSeparator)+os.Getenv("PATH"))
		mustRun("--config", file, "database", "add", "--engine", "mariadb", "--database", "test_sql", "sql")
		backup := func() string { return mustRun("--config", file, "backup", "sql", "--workers", "4") }
		cold := decodeBackup(backup())
		warm := decodeBackup(backup())
		if cold.Stats.UploadedBytes == 0 || warm.Stats.UploadedBytes != 0 || warm.Stats.ReusedBytes != int64(len(stream)) {
			t.Fatalf("SQL stream not fully reused: %+v %+v", cold.Stats, warm.Stats)
		}
		mustRun("--config", file, "verify", "--full")
		dest := filepath.Join(tmp, "recovered-db")
		mustRun(append(rescue, "restore", warm.Snapshot, "--to", dest)...)
		got, err := os.ReadFile(filepath.Join(dest, "sql.sql"))
		if err != nil || sha256.Sum256(got) != sha256.Sum256(stream) {
			t.Fatal("SQL stream changed after S3 round trip", err)
		}
		t.Log("verified 48 MiB SQL stream after cold and fully deduplicated backups")
	}
}
