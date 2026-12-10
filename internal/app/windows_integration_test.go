//go:build windows

package app

import (
	"bytes"
	"encoding/json"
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
	testWindowsIncrementalRoundTrip(t, "off")
}

func TestWindowsVSSIncrementalRoundTrip(t *testing.T) {
	if os.Getenv("SOVREL_TEST_VSS") != "1" {
		t.Skip("set SOVREL_TEST_VSS=1 on an elevated disposable Windows machine")
	}
	testWindowsIncrementalRoundTrip(t, "required")
}

func testWindowsIncrementalRoundTrip(t *testing.T, consistency string) {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("Windows local repository round trip\n")
	file := filepath.Join(source, "file.txt")
	if err := os.WriteFile(file, content, 0600); err != nil {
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
	config.SourceSnapshots = consistency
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
	run := func(command ...string) []byte {
		t.Helper()
		var out, log bytes.Buffer
		args := append([]string{"--config", configPath}, command...)
		if err := Run(t.Context(), args, &out, &log); err != nil {
			t.Fatalf("%v: %v\n%s\n%s", command, err, out.String(), log.String())
		}
		return out.Bytes()
	}
	backup := func() (string, model.Stats) {
		t.Helper()
		var result struct {
			Snapshot string
			Stats    model.Stats
		}
		if err := json.NewDecoder(bytes.NewReader(run("backup", "--all"))).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result.Snapshot, result.Stats
	}
	run("init")
	first, cold := backup()
	if cold.ReadBytes != int64(len(content)) || cold.UploadedBytes == 0 {
		t.Fatalf("initial backup: %+v", cold)
	}
	_, warm := backup()
	if warm.ReadBytes != 0 || warm.UploadedBytes != 0 || warm.ReusedBytes != int64(len(content)) {
		t.Fatalf("unchanged backup: %+v", warm)
	}
	if consistency == "off" {
		writer, err := os.OpenFile(file, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = writer.Close() })
		_, open := backup()
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if open.ReadBytes != int64(len(content)) || open.UploadedBytes != 0 {
			t.Fatalf("backup while file is open for writing: %+v", open)
		}
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	updated := bytes.Clone(content)
	updated[0] = 'w'
	if err := os.WriteFile(file, updated, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	latest, changed := backup()
	if changed.ReadBytes != int64(len(updated)) || changed.UploadedBytes == 0 {
		t.Fatalf("backup after a same-size edit with preserved last-write time: %+v", changed)
	}
	run("verify", "--full")
	for _, point := range []struct {
		id   string
		want []byte
	}{{first, content}, {latest, updated}} {
		dest := filepath.Join(root, "restore-"+point.id)
		run("restore", point.id, "--to", dest)
		restored, err := os.ReadFile(filepath.Join(dest, "source", "file.txt"))
		if err != nil || !bytes.Equal(restored, point.want) {
			t.Fatalf("restored file: %q, %v", restored, err)
		}
	}
}
