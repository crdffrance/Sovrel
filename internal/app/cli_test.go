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
	"runtime"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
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

func TestWorkerLimitAppliesToRepositoryCommands(t *testing.T) {
	commands := [][]string{
		{"backup", "--all"},
		{"restore", "snapshot", "--to", "/tmp/sovrel-restore"},
		{"verify"},
		{"prune"},
		{"status"},
		{"snapshots"},
	}
	for _, command := range commands {
		args := append(append([]string{}, command...), "--workers", "0")
		if err := Run(t.Context(), args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "workers must be between 1 and 16") {
			t.Fatalf("%v: got %v", args, err)
		}
	}
}

func TestConfigGetReadsValidatedSetupValues(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	repo := filepath.Join(dir, "repository")
	cache := filepath.Join(dir, "cache")
	vault := filepath.Join(dir, "vault")
	secret := filepath.Join(dir, "secret")
	public := filepath.Join(dir, "public")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackups: []\n", repo, cache, vault, secret, public)
	if err := os.WriteFile(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(file, 0600); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"cache_dir":                  cache + "\n",
		"local_vault":                vault + "\n",
		"secret_file":                secret + "\n",
		"secret_mode":                "file\n",
		"backup_time":                "02:15\n",
		"backup_interval":            "daily\n",
		"verify_interval":            "off\n",
		"prune_interval":             "off\n",
		"encryption":                 "on\n",
		"recovery_public_key":        public + "\n",
		"repository_bucket":          "\n",
		"repository_local_path":      repo + "\n",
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

func TestSkipLockedFilesConfigSwitch(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	data := fmt.Sprintf("# Keep this comment\nhost: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repository"), filepath.Join(dir, "cache"))
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(file, 0600); err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(file)
	if err != nil || config.options(file).StrictLockedFiles {
		t.Fatalf("expected the default to skip locked files: %v", err)
	}
	for _, value := range []string{"off", "on"} {
		if err := Run(t.Context(), []string{"--config", file, "config", "skip-locked-files", value}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		config, err := readConfig(file)
		if err != nil || config.skipLockedFiles() != (value == "on") {
			t.Fatalf("expected the policy to be %s: %v", value, err)
		}
	}
	current, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(current), "skip_locked_files: true") || !strings.Contains(string(current), "# Keep this comment") {
		t.Fatalf("setting the policy should preserve comments and write a boolean: %s (%v)", current, err)
	}
}

func TestSourceAddPreservesProtectedConfigAndComments(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	for _, path := range []string{first, second} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("# keep this note\nhost: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups:\n  - name: documents\n    retention_days: 45\n    roots:\n      - name: first\n        path: %q\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"), first)
	if err := writePrivateFixture(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"--config", file, "source", "add", second}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "# keep this note") {
		t.Fatal("existing YAML comment was lost")
	}
	if info, err := os.Stat(file); err != nil || !fixturePermissions(file, info, 0600) {
		t.Fatalf("configuration permissions changed: %v", err)
	}
	c, err := readConfig(file)
	if err != nil || len(c.Jobs) != 2 || c.Jobs[0].RetentionDays != 45 || c.Jobs[1].Name != generatedBackupName(second) || c.Jobs[1].Path != second {
		t.Fatalf("source was not added as an independent backup: %+v, %v", c.Jobs, err)
	}
	if err := Run(context.Background(), []string{"--config", file, "source", "add", second}, io.Discard, io.Discard); err != nil {
		t.Fatalf("idempotent add failed: %v", err)
	}
	afterDuplicate, _ := os.ReadFile(file)
	if !bytes.Equal(updated, afterDuplicate) {
		t.Fatal("duplicate add changed configuration")
	}
	out.Reset()
	if err := Run(context.Background(), []string{"--config", file, "source", "list"}, &out, io.Discard); err != nil || !strings.Contains(out.String(), generatedBackupName(second)+"\tsecond\t"+second) {
		t.Fatalf("source list: %q, %v", out.String(), err)
	}
	base := t.TempDir()
	m := managedPlan{Binding: binding(c), Roots: map[string]allowedTree{"data": {Path: base}}, IDs: map[string]string{"data/live": "pin"}}
	m.Active.Folders = []string{"data/live", "data/unpinned"}
	m.Proposed.Folders = []string{"data/pending"}
	if err := privateWrite(file+".console", m); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"source", "list"}, {"list", "files"}} {
		out.Reset()
		if err := Run(context.Background(), append([]string{"--config", file}, args...), &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if strings.Count(out.String(), filepath.Join(base, "live")) != 1 || strings.Contains(out.String(), "pending") || strings.Contains(out.String(), "unpinned") || !strings.Contains(out.String(), second) {
			t.Fatalf("%v returned %q", args, out.String())
		}
	}
}

func TestSourceAddCanCreateAJob(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "photos")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"))
	if err := writePrivateFixture(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), []string{"--config", file, "source", "add", "--job", "media", source}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(file)
	if err != nil || len(c.Jobs) != 1 || c.Jobs[0].Name != "media" || c.Jobs[0].RetentionDays != 30 || len(c.Jobs[0].Roots) != 1 {
		t.Fatalf("new source job: %+v, %v", c.Jobs, err)
	}
}

func TestSourceAddPreservesInlineCredentials(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "data")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {bucket: test, access_key_id: ACCESS, secret_access_key: SECRET}\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "cache"))
	if err := os.WriteFile(file, []byte(config), 0640); err != nil {
		t.Fatal(err)
	}
	// Set the exact fixture permissions even with a restrictive umask.
	if err := privatefile.Restrict(file, 0640); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := Run(context.Background(), []string{"--config", file, "source", "add", source}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "ACCESS") || strings.Contains(output.String(), "SECRET") {
		t.Fatal("source command printed credentials")
	}
	c, err := readConfig(file)
	if err != nil || c.Repository.AccessKeyID != "ACCESS" || c.Repository.SecretAccessKey != "SECRET" {
		t.Fatalf("inline credentials changed: %v", err)
	}
	if info, err := os.Stat(file); err != nil || !fixturePermissions(file, info, 0640) {
		t.Fatalf("configuration permissions changed: %v", err)
	}
}

func TestSourceExcludeAcceptsAbsolutePathAndIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("# important\nhost: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups:\n  - name: documents\n    roots:\n      - name: source\n        path: %q\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"), source)
	if err := writePrivateFixture(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--config", file, "source", "exclude", filepath.Join(source, "volatile"), "--job", "documents", "--name", "source"}
	if err := Run(context.Background(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(file)
	if err != nil || len(c.Jobs[0].Roots[0].Exclude) != 1 || c.Jobs[0].Roots[0].Exclude[0] != "volatile" {
		t.Fatalf("exclusion was not saved: %+v, %v", c.Jobs, err)
	}
	before, _ := os.ReadFile(file)
	if err := Run(context.Background(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(file)
	if !bytes.Equal(before, after) || !bytes.Contains(after, []byte("# important")) {
		t.Fatal("idempotent exclusion changed configuration or lost comments")
	}
}

func TestInlineS3CredentialsRequireProtectedConfig(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	config := []byte(fmt.Sprintf("host: test\nrepository: {bucket: test, access_key_id: access, secret_access_key: secret}\ncache_dir: %q\nbackups: []\n", filepath.Join(filepath.Dir(file), "cache")))
	if err := os.WriteFile(file, config, 0644); err != nil {
		t.Fatal(err)
	}
	// Set the exact fixture permissions even with a restrictive umask.
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(file); err == nil {
		t.Fatal("world-readable S3 credentials were accepted")
	}
	if err := privatefile.Restrict(file, 0640); err != nil {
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
	if err = privatefile.Restrict(secret, 0600); err != nil {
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
	lock, err := acquire(ctx, s, v, "one", "backup", store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = acquire(ctx, s, v, "two", "prune", store.Config{}); !errors.Is(err, ErrRepositoryBusy) {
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
	next, err := acquire(ctx, s, v, "two", "restore", store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = lock.useReconnectedStore(ctx, s); err == nil {
		t.Fatal("resumed backup accepted another operation's lock")
	}
	if err = lock.release(); err == nil {
		t.Fatal("late release replaced new owner's lock")
	}
	if err := rememberRelease(dir, v, lock.busy); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireWithRecovery(ctx, s, v, "two", "backup", store.Config{}, dir); !errors.Is(err, ErrRepositoryBusy) {
		t.Fatal("old release proof unlocked active operation", err)
	}
	if err := rememberRelease(dir, v, next.busy); err != nil {
		t.Fatal(err)
	}
	recovered, err := acquireWithRecovery(ctx, s, v, "two", "backup", store.Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if finishedOwner(dir, v, next.busy) {
		t.Fatal("release proof was not consumed")
	}
	// Simulate a process that cannot finish its final network request.
	// No deferred handler gets a chance to write a second receipt.
	recovered.cas = failedRelease{recovered.cas}
	if err = recovered.releaseFinished(dir); !errors.Is(err, store.ErrConflict) || !finishedOwner(dir, v, recovered.busy) {
		t.Fatal("missing proof after failed release", err)
	}
	retry, err := acquireWithRecovery(ctx, s, v, "two", "backup", store.Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = retry.release(); err != nil {
		t.Fatal(err)
	}
}

type failedRelease struct{ store.CASStore }

func (failedRelease) Replace(context.Context, string, []byte, []byte) error {
	return store.ErrConflict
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
	if e := writePrivateFixture(secret, key, 0600); e != nil {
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
	if e := writePrivateFixture(file, []byte(cfg), 0600); e != nil {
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

func fixturePermissions(path string, info os.FileInfo, want os.FileMode) bool {
	if runtime.GOOS == "windows" {
		return privatefile.CheckConfig(path, info) == nil
	}
	return info.Mode().Perm() == want
}
func writePrivateFixture(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path, data, mode); err != nil {
		return err
	}
	return privatefile.Restrict(path, mode)
}
