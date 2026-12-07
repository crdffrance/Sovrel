package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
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
	rand.Read(nonce[:])
	remote := store.Config{Bucket: bucket, Region: os.Getenv("AWS_REGION"), Endpoint: os.Getenv("SOVREL_TEST_S3_ENDPOINT"), Prefix: "sovrel-integration/" + hex.EncodeToString(nonce[:]), PathStyle: true}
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
	rand.Read(key)
	if err = os.WriteFile(secret, key, 0600); err != nil {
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
	}
	repo := map[string]any{"bucket": remote.Bucket, "region": remote.Region, "prefix": remote.Prefix, "endpoint": remote.Endpoint, "path_style": true}
	file := filepath.Join(tmp, "backup.yaml")
	writeConfig(file, map[string]any{"host": "source", "cache_dir": filepath.Join(tmp, "cache"), "repository": repo, "local_vault": filepath.Join(tmp, "binding"), "secret_file": secret, "recovery_public_key": public, "backups": []any{map[string]any{"name": "docs", "roots": []any{map[string]any{"name": "docs", "path": source}}}}})
	initOut := mustRun("--config", file, "init")
	fp := strings.TrimPrefix(strings.SplitN(initOut, "\n", 2)[0], "repository fingerprint: ")
	mustRun("--config", file, "backup", "--all")
	second := mustRun("--config", file, "backup", "--all")
	var report struct {
		Snapshot string
		Stats    model.Stats
	}
	if err = json.Unmarshal([]byte(strings.SplitN(second, "\n", 2)[0]), &report); err != nil {
		t.Fatal(err)
	}
	if report.Stats.UploadedBytes != 0 || report.Stats.ReadBytes != 0 {
		t.Fatal("warm run retransmitted or reread source content")
	}
	blank := filepath.Join(tmp, "recovery.yaml")
	writeConfig(blank, map[string]any{"host": "rescue", "cache_dir": filepath.Join(tmp, "blank-cache"), "repository": repo})
	rescue := []string{"--config", blank, "--identity", private, "--fingerprint", fp}
	mustRun(append(rescue, "verify", "--full")...)
	dest := filepath.Join(tmp, "restored")
	mustRun(append(rescue, "restore", report.Snapshot, "--to", dest)...)
	got, err := os.ReadFile(filepath.Join(dest, "docs", "note"))
	if err != nil || !bytes.Equal(content, got) {
		t.Fatal("restore did not match original", err)
	}
	packs, err := s.List(ctx, "packs/")
	if err != nil || len(packs) != 1 {
		t.Fatal("expected one test pack", err)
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
}
