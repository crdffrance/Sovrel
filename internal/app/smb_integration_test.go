//go:build darwin || windows

package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestSMBBackupRestoreIntegration(t *testing.T) {
	share := os.Getenv("SOVREL_TEST_SMB_SHARE")
	if share == "" {
		t.Skip("set SOVREL_TEST_SMB_SHARE for a disposable share")
	}
	port, err := strconv.Atoi(os.Getenv("SOVREL_TEST_SMB_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	want := []byte("Sovrel SMB integration round trip\n")
	if err := os.WriteFile(filepath.Join(source, "file.txt"), want, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private.json")
	public := filepath.Join(root, "public.json")
	if err := vault.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("SMB integration test secret phrase of sufficient length\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.yaml")
	config := Config{Host: "smb-test", Repository: store.Config{Prefix: fmt.Sprintf("sovrel-test-%d", time.Now().UnixNano()), SMB: &store.SMBConfig{Share: share, Username: os.Getenv("SOVREL_TEST_SMB_USER"), Password: os.Getenv("SOVREL_TEST_SMB_PASSWORD"), Port: port}}, CacheDir: filepath.Join(root, "cache"), LocalVault: filepath.Join(root, "vault.json"), SecretFile: secret, SecretMode: "phrase", PublicKey: public, Encryption: "aes-256-gcm", RetentionDays: 30, Jobs: []model.Job{{Path: source}}}
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(configPath, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for _, command := range [][]string{{"init"}, {"backup", "--all"}, {"verify", "--full"}, {"restore", "latest", "--to", filepath.Join(root, "restored")}} {
		var out, log bytes.Buffer
		args := append([]string{"--config", configPath}, command...)
		if err := Run(ctx, args, &out, &log); err != nil {
			t.Fatalf("%v: %v\n%s\n%s", command, err, out.String(), log.String())
		}
	}
	restored, err := os.ReadFile(filepath.Join(root, "restored", "source", "file.txt"))
	if err != nil || !bytes.Equal(restored, want) {
		t.Fatalf("restored file: %q, %v", restored, err)
	}
	checkSMBLockReleaseAfterDisconnect(t, config)
}

func checkSMBLockReleaseAfterDisconnect(t *testing.T, config Config) {
	t.Helper()
	ctx := t.Context()
	repo, err := store.OpenExisting(ctx, config.Repository)
	if err != nil {
		t.Fatal(err)
	}
	closer := repo.(io.Closer)
	t.Cleanup(func() { _ = closer.Close() })
	v, err := vault.Load(config.LocalVault, config.SecretFile)
	if err != nil {
		t.Fatal(err)
	}
	release, err := acquire(ctx, repo, v, config.Host, "backup", config.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatalf("release after disconnect: %v", err)
	}
	fresh, err := store.OpenExisting(ctx, config.Repository)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.(io.Closer).Close() })
	lock, _, err := readLock(ctx, fresh, v)
	if err != nil || lock.Token != "" {
		t.Fatalf("expected the recovered repository lock to be free: %v", err)
	}
}
