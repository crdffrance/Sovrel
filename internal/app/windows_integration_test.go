//go:build windows

package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestWindowsLocalRoundTrip(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("Windows local repository round trip\n")
	if err := os.WriteFile(filepath.Join(source, "file.txt"), content, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private.json")
	public := filepath.Join(root, "public.json")
	if err := vault.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("A Windows integration test phrase of sufficient length\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.yaml")
	config := Config{Host: "windows-test", Repository: store.Config{LocalPath: filepath.Join(root, "repository"), Prefix: "sovrel/windows-test"}, CacheDir: filepath.Join(root, "cache"), LocalVault: filepath.Join(root, "vault.json"), SecretFile: secret, SecretMode: "phrase", PublicKey: public, Encryption: "aes-256-gcm", RetentionDays: 30}
	config.Jobs = []model.Job{{Path: source}}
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
	for _, command := range [][]string{{"init"}, {"backup", "--all"}, {"verify", "--full"}, {"restore", "latest", "--to", filepath.Join(root, "restored")}} {
		var out, log bytes.Buffer
		args := append([]string{"--config", configPath}, command...)
		if err := Run(context.Background(), args, &out, &log); err != nil {
			t.Fatalf("%v: %v\n%s\n%s", command, err, out.String(), log.String())
		}
	}
	restored, err := os.ReadFile(filepath.Join(root, "restored", "source", "file.txt"))
	if err != nil || !bytes.Equal(restored, content) {
		t.Fatalf("restored file: %q, %v", restored, err)
	}
}
