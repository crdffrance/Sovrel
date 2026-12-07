package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/vault"
)

func TestSimpleBackupAndRestorePaths(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "etc")
	second := filepath.Join(dir, "home")
	for _, source := range []string{first, second} {
		if err := os.Mkdir(source, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := vault.Keygen(filepath.Join(dir, "private"), public); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("# keep comment\nhost: test\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "vault"), secret, public, filepath.Join(dir, "cache"))
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var out, log bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		log.Reset()
		return Run(context.Background(), append([]string{"--config", configFile}, args...), &out, &log)
	}
	if err := run("init"); err != nil {
		t.Fatal(err)
	}
	if err := run("backup", "files", "--path", first+"/"); err != nil {
		t.Fatalf("first backup: %v\n%s", err, log.String())
	}
	if err := run("backup", "files", "--path", first); err != nil {
		t.Fatalf("repeat backup: %v\n%s", err, log.String())
	}
	if err := run("backup", "files", "--path", second); err != nil {
		t.Fatalf("second source backup: %v\n%s", err, log.String())
	}
	c, err := readConfig(configFile)
	if err != nil || len(c.Jobs) != 1 || c.Jobs[0].Name != "files" || len(c.Jobs[0].Roots) != 2 {
		t.Fatalf("configured sources: %+v, %v", c.Jobs, err)
	}
	if err := run("backup", "list"); err != nil || !strings.Contains(out.String(), "files\tetc\t"+first) || !strings.Contains(out.String(), "files\thome\t"+second) {
		t.Fatalf("backup list: %v, %q", err, out.String())
	}
	if err := run("restore", "list"); err != nil || !strings.Contains(out.String(), "\ttest\tfiles\n") {
		t.Fatalf("restore list: %v, %q", err, out.String())
	}
	to := filepath.Join(dir, "restore")
	if err := run("restore", "--path", filepath.Join(first, "note.txt"), "--to", to); err != nil {
		t.Fatalf("restore latest absolute path: %v\n%s", err, log.String())
	}
	restored, err := os.ReadFile(filepath.Join(to, "etc", "note.txt"))
	if err != nil || string(restored) != first {
		t.Fatalf("restored file: %q, %v", restored, err)
	}
	if err := run("backup", "remove", second); err != nil {
		t.Fatal(err)
	}
	c, err = readConfig(configFile)
	if err != nil || len(c.Jobs) != 1 || len(c.Jobs[0].Roots) != 1 {
		t.Fatalf("removed source: %+v, %v", c.Jobs, err)
	}
	if err := run("backup", "remove", first); err != nil {
		t.Fatal(err)
	}
	c, err = readConfig(configFile)
	if err != nil || len(c.Jobs) != 0 {
		t.Fatalf("removed final source: %+v, %v", c.Jobs, err)
	}
	configBytes, err := os.ReadFile(configFile)
	if err != nil || !bytes.Contains(configBytes, []byte("# keep comment")) {
		t.Fatalf("comment lost: %v", err)
	}
}

func TestSimpleBackupDryRunDoesNotEditConfig(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "etc")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: []\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"))
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"--config", configFile, "backup", "files", "--path", source, "--dry-run"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(configFile)
	if err != nil || string(after) != config {
		t.Fatalf("dry run changed configuration: %v", err)
	}
}

func TestExistingFileJobAndAbsoluteRestorePath(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "etc")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(dir, "config.yaml")
	config := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nbackups:\n  - name: documents\n    roots:\n      - name: system\n        path: %q\n", filepath.Join(dir, "repo"), filepath.Join(dir, "cache"), source+"/")
	if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(configFile)
	if err != nil {
		t.Fatal(err)
	}
	job, updated, err := prepareBackupPaths(context.Background(), configFile, c, []string{source + "/"}, "", false, 4, io.Discard, io.Discard)
	if err != nil || job != "documents" || len(updated.Jobs) != 1 || len(updated.Jobs[0].Roots) != 1 {
		t.Fatalf("existing source should be reused: %q, %+v, %v", job, updated.Jobs, err)
	}
	selection, matchedJob, err := resolveRestorePath(updated, filepath.Join(source, "hosts"), "")
	if err != nil || selection != "system/hosts" || matchedJob != "documents" {
		t.Fatalf("absolute selection: %q, %q, %v", selection, matchedJob, err)
	}
}
