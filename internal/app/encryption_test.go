package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

func TestUnencryptedBackupRestoreAndModePin(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	if err := os.Mkdir(path("source"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("source/message.txt"), []byte("plain repository backup"), 0600); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("secret"), key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := vault.Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nencryption: off\nbackups:\n  - path: %q\n", path("repo"), path("cache"), path("vault"), path("secret"), path("public"), path("source"))
	if err := os.WriteFile(path("config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.yaml", "secret"} {
		if err := privatefile.Restrict(path(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) error {
		return Run(ctx, append([]string{"--config", path("config.yaml")}, args...), io.Discard, io.Discard)
	}
	if err := run("config", "encryption", "on"); err != nil {
		t.Fatal(err)
	}
	if err := run("config", "encryption", "off"); err != nil {
		t.Fatal(err)
	}
	if err := run("init"); err != nil {
		t.Fatal(err)
	}
	if err := run("backup", "--all"); err != nil {
		t.Fatal(err)
	}
	if err := run("restore", "latest", "--to", path("restore")); err != nil {
		t.Fatal(err)
	}
	if err := run("verify", "--full"); err != nil {
		t.Fatalf("full verification of clear repository: %v", err)
	}
	if err := run("prune", "--apply"); err != nil {
		t.Fatalf("retention cleanup of clear repository: %v", err)
	}
	got, err := os.ReadFile(path("restore/source/message.txt"))
	if err != nil || string(got) != "plain repository backup" {
		t.Fatalf("restore: %v", err)
	}
	checkOfflineCipherRecovery(t, dir, "plain repository backup")
	if err := run("config", "encryption", "on"); err == nil {
		t.Fatal("initialized repository accepted a mode change")
	}
	if err := os.WriteFile(path("config.yaml"), []byte(strings.Replace(config, "encryption: off", "encryption: on", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("snapshots"); err == nil || !strings.Contains(err.Error(), "differs from initialized repository") {
		t.Fatalf("mode mismatch was accepted: %v", err)
	}
}

func TestXChaChaBackupRestoreVerifyAndPrune(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	if err := os.Mkdir(path("source"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("source/message.txt"), []byte("XChaCha repository backup"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("secret"), secret, 0600); err != nil {
		t.Fatal(err)
	}
	if err := vault.Keygen(path("private"), path("public")); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nencryption: xchacha20-poly1305\nbackups:\n  - path: %q\n", path("repo"), path("cache"), path("vault"), path("secret"), path("public"), path("source"))
	if err := os.WriteFile(path("config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.yaml", "secret"} {
		if err := privatefile.Restrict(path(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) error {
		return Run(ctx, append([]string{"--config", path("config.yaml")}, args...), io.Discard, io.Discard)
	}
	if err := run("config", "encryption", "xchacha20-poly1305"); err != nil {
		t.Fatal(err)
	}
	for _, command := range [][]string{{"init"}, {"backup", "--all"}, {"restore", "latest", "--to", path("restore")}, {"verify", "--full"}, {"prune", "--apply"}} {
		if err := run(command...); err != nil {
			t.Fatalf("%v: %v", command, err)
		}
	}
	got, err := os.ReadFile(path("restore/source/message.txt"))
	if err != nil || string(got) != "XChaCha repository backup" {
		t.Fatalf("restored file: %q, %v", got, err)
	}
	checkOfflineCipherRecovery(t, dir, "XChaCha repository backup")
	if err := run("config", "encryption", "aes-256-gcm"); err == nil {
		t.Fatal("initialized repository accepted a cipher change")
	}
	if err := os.WriteFile(path("config.yaml"), []byte(strings.Replace(config, "xchacha20-poly1305", "aes-256-gcm", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("snapshots"); err == nil || !strings.Contains(err.Error(), "differs from initialized repository") {
		t.Fatalf("cipher mismatch was accepted: %v", err)
	}
}

func checkOfflineCipherRecovery(t *testing.T, dir, want string) {
	t.Helper()
	path := func(name string) string { return filepath.Join(dir, name) }
	v, err := vault.Load(path("vault"), path("secret"))
	if err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("host: rescue\nrepository: {local_path: %q}\ncache_dir: %q\n", path("repo"), path("rescue-cache"))
	configPath := path("rescue.yaml")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(fingerprint string, args ...string) error {
		flags := []string{"--config", configPath, "--identity", path("private"), "--fingerprint", fingerprint}
		return Run(t.Context(), append(flags, args...), io.Discard, io.Discard)
	}
	if err := run(strings.Repeat("0", 64), "snapshots"); err == nil || !strings.Contains(err.Error(), "fingerprint mismatch") {
		t.Fatalf("wrong recovery fingerprint: %v", err)
	}
	if err := run(v.Fingerprint(), "verify", "--full"); err != nil {
		t.Fatal(err)
	}
	if err := run(v.Fingerprint(), "restore", "latest", "--to", path("rescue")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path("rescue/source/message.txt")); err != nil || string(got) != want {
		t.Fatalf("offline restored %q: %v", got, err)
	}
	if err := os.WriteFile(configPath, []byte(config+"encryption: aes-256-gcm\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(v.Fingerprint(), "snapshots"); err == nil || !strings.Contains(err.Error(), "differs from initialized repository") {
		t.Fatalf("wrong explicitly configured cipher: %v", err)
	}
}
