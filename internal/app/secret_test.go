package app

import (
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestSecretConvertUpdatesConfigAndKeepsRepository(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFixture(path("secret"), secret, 0600); err != nil {
		t.Fatal(err)
	}
	if err := vault.Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(ctx, store.Config{LocalPath: path("repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(interface{ Close() error }).Close()
	before, err := vault.Init(ctx, s, path("vault"), path("secret"), path("public"), false)
	if err != nil {
		t.Fatal(err)
	}
	source := path("source")
	if err = os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(source, "before.txt"), []byte("backup made before conversion"), 0600); err != nil {
		t.Fatal(err)
	}
	config := Config{Host: "test-host", Repository: store.Config{LocalPath: path("repo")},
		CacheDir: path("cache"), LocalVault: path("vault"), SecretFile: path("secret"),
		SecretMode: "file", PublicKey: path("public"), Jobs: []model.Job{{Name: "files", Path: source}}}
	encoded, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = writePrivateFixture(path("config.yaml"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err = Run(ctx, []string{"--config", path("config.yaml"), "backup", "--all"}, io.Discard, io.Discard); err != nil {
		t.Fatalf("backup before conversion: %v", err)
	}
	phrase := "A private phrase that can unlock existing backups"
	var output strings.Builder
	if err = runSecretConvert(ctx, path("config.yaml"), strings.NewReader(phrase+"\n"+phrase+"\n"), &output); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), phrase) {
		t.Fatal("phrase was echoed")
	}
	updated, err := readConfig(path("config.yaml"))
	if err != nil || updated.SecretMode != "phrase" {
		t.Fatalf("configuration was not converted: %v", err)
	}
	after, err := vault.Load(updated.LocalVault, updated.SecretFile)
	if err != nil || after.Fingerprint() != before.Fingerprint() {
		t.Fatalf("vault identity changed: %v", err)
	}
	if err = vault.Validate(ctx, s, after); err != nil {
		t.Fatal(err)
	}
	if err = Run(ctx, []string{"--config", path("config.yaml"), "restore", "latest", "--to", path("restore")}, io.Discard, io.Discard); err != nil {
		t.Fatalf("restore after conversion: %v", err)
	}
	restored, err := os.ReadFile(path("restore/source/before.txt"))
	if err != nil || string(restored) != "backup made before conversion" {
		t.Fatalf("existing backup was not restored: %v", err)
	}
	if lock, _, err := readLock(ctx, s, after); err != nil || lock.Token != "" {
		t.Fatalf("conversion left a repository lock: %v", err)
	}
}
