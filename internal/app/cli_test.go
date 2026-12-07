package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestPreviewWorksWithoutRepositoryOrCredentials(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Documents/keep", "Documents/private/omit", "Photos/unselected"} {
		p := filepath.Join(dir, "input", name)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(name), 0600); e != nil {
			t.Fatal(e)
		}
	}
	c := fmt.Sprintf("cache_dir: %q\nrepository: {bucket: unavailable}\nbackups:\n  - name: nas\n    roots:\n      - name: nas\n        path: %q\n        include: [Documents]\n        exclude: [Documents/private]\n", filepath.Join(dir, "cache"), filepath.Join(dir, "input"))
	cf := filepath.Join(dir, "settings")
	if e := os.WriteFile(cf, []byte(c), 0600); e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	if e := Run(context.Background(), []string{"--config", cf, "backup", "nas", "--dry-run"}, &out, io.Discard); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), "include\tnas/Documents/keep") || !strings.Contains(out.String(), "exclude\tnas/Documents/private") || strings.Contains(out.String(), "include\tnas/Photos") {
		t.Fatal(out.String())
	}
	if _, e := os.Stat(filepath.Join(dir, "cache")); !errors.Is(e, os.ErrNotExist) {
		t.Fatalf("dry run wrote cache: %v", e)
	}
}

func TestConfigGetReadsValidatedSetupValues(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	config := `host: test
repository: {local_path: /tmp/sovrel-repository}
cache_dir: /tmp/sovrel-cache
local_vault: /tmp/sovrel-vault
secret_file: /tmp/sovrel-secret
recovery_public_key: /tmp/sovrel-public
backups: []
`
	if err := os.WriteFile(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"cache_dir":                  "/tmp/sovrel-cache\n",
		"local_vault":                "/tmp/sovrel-vault\n",
		"secret_file":                "/tmp/sovrel-secret\n",
		"secret_mode":                "file\n",
		"recovery_public_key":        "/tmp/sovrel-public\n",
		"repository_bucket":          "\n",
		"repository_local_path":      "/tmp/sovrel-repository\n",
		"repository_has_credentials": "false\n",
	} {
		var out bytes.Buffer
		if err := Run(context.Background(), []string{"--config", file, "config-get", field}, &out, io.Discard); err != nil {
			t.Fatalf("%s: %v", field, err)
		}
		if got := out.String(); got != want {
			t.Fatalf("%s: got %q, want %q", field, got, want)
		}
	}
	if err := Run(context.Background(), []string{"--config", file, "config-get", "unknown"}, io.Discard, io.Discard); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestInlineS3CredentialsRequireProtectedConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	config := []byte("host: test\nrepository: {bucket: test, access_key_id: access, secret_access_key: secret}\ncache_dir: /tmp/sovrel-cache\nbackups: []\n")
	if err := os.WriteFile(file, config, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(file); err == nil {
		t.Fatal("world-readable S3 credentials were accepted")
	}
	if err := os.Chmod(file, 0640); err != nil {
		t.Fatal(err)
	}
	parsed, err := readConfig(file)
	if err != nil || parsed.Repository.AccessKeyID != "access" || parsed.Repository.SecretAccessKey != "secret" {
		t.Fatalf("protected inline credentials: %v", err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"--config", file, "config-get", "repository_has_credentials"}, &out, io.Discard); err != nil || out.String() != "true\n" {
		t.Fatalf("credential presence query: %q, %v", out.String(), err)
	}
	if strings.Contains(out.String(), "access") || strings.Contains(out.String(), "secret") {
		t.Fatal("credential query leaked a key")
	}
	if err := os.WriteFile(file, []byte("host: test\nrepository: {bucket: test, access_key_id: access}\ncache_dir: /tmp/sovrel-cache\nbackups: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(file); err == nil {
		t.Fatal("incomplete inline credentials were accepted")
	}
}

func TestExclusiveRepositoryAccess(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, err := store.New(ctx, store.Config{LocalPath: filepath.Join(dir, "repository")})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := s.(io.Closer); ok {
		defer c.Close()
	}
	b := make([]byte, 32)
	rand.Read(b)
	secret := filepath.Join(dir, "secret")
	if err = os.WriteFile(secret, b, 0600); err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(dir, "pub")
	if err = vault.Keygen(filepath.Join(dir, "key"), pub); err != nil {
		t.Fatal(err)
	}
	v, err := vault.Init(ctx, s, filepath.Join(dir, "vault"), secret, pub, false)
	if err != nil {
		t.Fatal(err)
	}
	release, err := acquire(ctx, s, v, "one", "backup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = acquire(ctx, s, v, "two", "prune"); err == nil {
		t.Fatal("concurrent prune acquired lock")
	}
	if err = unlock(ctx, s, v, "wrong"); err == nil {
		t.Fatal("stale owner released lock")
	}
	l, _, err := readLock(ctx, s, v)
	if err != nil {
		t.Fatal(err)
	}
	if err = unlock(ctx, s, v, l.Token); err != nil {
		t.Fatal(err)
	}
	next, err := acquire(ctx, s, v, "two", "restore")
	if err != nil {
		t.Fatal(err)
	}
	if err = release(); err == nil {
		t.Fatal("late release replaced new owner's lock")
	}
	if err = next(); err != nil {
		t.Fatal(err)
	}
}

func TestOneFailedJobKeepsOtherSnapshotAndFailsTask(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	source := filepath.Join(dir, "files")
	if e := os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(source, "note"), []byte("hello"), 0600); e != nil {
		t.Fatal(e)
	}
	key := make([]byte, 32)
	rand.Read(key)
	secret := filepath.Join(dir, "secret")
	if e := os.WriteFile(secret, key, 0600); e != nil {
		t.Fatal(e)
	}
	pub := filepath.Join(dir, "public")
	if e := vault.Keygen(filepath.Join(dir, "private"), pub); e != nil {
		t.Fatal(e)
	}
	cfg := fmt.Sprintf(`host: test
repository: {local_path: %q}
local_vault: %q
secret_file: %q
recovery_public_key: %q
cache_dir: %q
backups:
  - name: offline
    roots: [{name: unas, path: %q, marker: .mounted}]
  - name: good
    roots: [{name: docs, path: %q}]
`, filepath.Join(dir, "repo"), filepath.Join(dir, "vault"), secret, pub, filepath.Join(dir, "cache"), source, source)
	file := filepath.Join(dir, "settings")
	if e := os.WriteFile(file, []byte(cfg), 0600); e != nil {
		t.Fatal(e)
	}
	var stdout, stderr bytes.Buffer
	run := func(flags ...string) error {
		return Run(ctx, append([]string{"--config", file}, flags...), &stdout, &stderr)
	}
	if e := run("init"); e != nil {
		t.Fatal(e)
	}
	if e := run("backup", "--all"); e == nil || !strings.Contains(e.Error(), "offline") {
		t.Fatalf("expected offline source failure: %v", e)
	}
	if strings.Contains(stdout.String(), "apply=true") {
		t.Fatal("pruned after failed backup")
	}
	stdout.Reset()
	if e := run("snapshots"); e != nil {
		t.Fatal(e)
	}
	if !strings.HasSuffix(stdout.String(), "\tgood\n") || strings.Count(strings.TrimSpace(stdout.String()), "\n") != 0 {
		t.Fatal(stdout.String())
	}
}
