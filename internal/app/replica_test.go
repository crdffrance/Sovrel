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

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestReplicaSyncAndOfflineRecovery(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "note"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	private, public := filepath.Join(dir, "private"), filepath.Join(dir, "public")
	if err := vault.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	primary, replica := filepath.Join(dir, "primary"), filepath.Join(dir, "replica")
	config := filepath.Join(dir, "config.yaml")
	writeConfig := func(mirror bool) {
		t.Helper()
		contents := fmt.Sprintf("host: test\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackups: [{name: docs, path: %q, alias: docs}]\n", primary, filepath.Join(dir, "cache"), filepath.Join(dir, "vault"), secret, public, source)
		if mirror {
			contents += fmt.Sprintf("replica: {local_path: %q}\n", replica)
		}
		if err := os.WriteFile(config, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if err := privatefile.Restrict(config, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(false)
	run := func(args ...string) (string, string, error) {
		var out, log bytes.Buffer
		err := RunCLI(context.Background(), append([]string{"--config", config}, args...), &out, &log)
		return out.String(), log.String(), err
	}
	initOutput, _, err := run("init")
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := strings.TrimPrefix(strings.SplitN(initOutput, "\n", 2)[0], "repository fingerprint: ")
	// Pause status on its first output byte, before it lists commits.
	// The backup must still be able to publish its first snapshot.
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() {
		e := RunCLI(t.Context(), []string{"--config", config, "status"}, writer, io.Discard)
		writer.CloseWithError(e)
	}()
	if _, err := io.ReadFull(reader, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	_, log, err := run("backup", "--all")
	if remaining, e := io.ReadAll(reader); e != nil || !bytes.Contains(remaining, []byte("source=test/docs ")) {
		t.Fatalf("status during backup: %v %s %s", e, remaining, log)
	}
	if err != nil || strings.Contains(log, "Indexing sources") {
		t.Fatalf("first backup rescanned sources: %v, %s", err, log)
	}
	if files, bytes := loadProgressEstimate(filepath.Join(dir, "cache", fingerprint), "docs"); files != 1 || bytes != 5 {
		t.Fatalf("progress estimate missing: files=%d bytes=%d", files, bytes)
	}
	status, _, err := run("status")
	if err != nil || !strings.Contains(status, "last_complete_verification=never") {
		t.Fatalf("backup unexpectedly ran repository verification: %v, %s", err, status)
	}
	writeConfig(true)
	if _, _, err := run("backup", "--all"); err == nil || !strings.Contains(err.Error(), "replica") {
		t.Fatalf("backup accepted an unsynchronized replica: %v", err)
	}
	if _, _, err := run("replica", "sync"); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after a primary pack PUT and before the mirrored index.
	primaryStore, err := store.New(t.Context(), store.Config{LocalPath: primary})
	if err != nil {
		t.Fatal(err)
	}
	v, err := vault.Load(filepath.Join(dir, "vault"), secret)
	if err != nil {
		t.Fatal(err)
	}
	status, _, err = run("status")
	if err != nil {
		t.Fatal(err)
	}
	// A monitor may read committed headers during a backup, without
	// touching the writer's lock or allowing another writer to enter.
	lock, err := acquire(t.Context(), primaryStore, v, "other", "backup", store.Config{LocalPath: primary})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, e := run("status"); e != nil || got != status {
		t.Fatalf("concurrent status: %v %s", e, got)
	}
	if _, _, e := run("backup", "--all"); e == nil || !strings.Contains(e.Error(), "repository locked") {
		t.Fatalf("second writer: %v", e)
	}
	if e := lock.release(); e != nil {
		t.Fatal(e)
	}
	content := []byte("second")
	orphan, err := engine.WritePack(t.Context(), primaryStore, v, map[string][]byte{v.ID("chunk", content): content})
	if err != nil {
		t.Fatal(err)
	}
	if err := primaryStore.Delete(t.Context(), "indexes/"+orphan); err != nil {
		t.Fatal(err)
	}
	if err := primaryStore.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "note"), []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("backup", "--all"); err != nil {
		t.Fatal(err)
	}
	replicaStore, err := store.New(t.Context(), store.Config{LocalPath: replica})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replicaStore.Get(t.Context(), "packs/"+orphan); err != nil {
		t.Fatalf("interrupted pack was not replayed to replica: %v", err)
	}
	if _, err := replicaStore.Get(t.Context(), "indexes/"+orphan); err != nil {
		t.Fatalf("recovered index was not replicated: %v", err)
	}
	if err := replicaStore.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
	recovery := filepath.Join(dir, "recovery.yaml")
	data := fmt.Sprintf("host: rescue\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: []\n", replica, filepath.Join(dir, "recovery-cache"))
	if err := os.WriteFile(recovery, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(recovery, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--config", recovery, "--identity", private, "--fingerprint", fingerprint}
	var listing bytes.Buffer
	if err := Run(t.Context(), append(args, "snapshots"), &listing, io.Discard); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(listing.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("replica does not contain both generations: %s", listing.String())
	}
	id := strings.SplitN(lines[0], "\t", 2)[0]
	if err := os.Rename(primary, primary+"-offline"); err != nil {
		t.Fatal(err)
	}
	if result, _, err := run("replica", "verify", "--expect", id); err != nil || !strings.Contains(result, "2 snapshot(s)") {
		t.Fatalf("independent replica verification: %s %v", result, err)
	}
	if _, _, err := run("replica", "verify", "--expect", strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing expected replica snapshot: %v", err)
	}

	dest := filepath.Join(dir, "restored")
	if err := Run(t.Context(), append(args, "restore", id, "--to", dest), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "docs", "note"))
	if err != nil || string(got) != "second" {
		t.Fatalf("replica restore: %q, %v", got, err)
	}
	corrupt := filepath.Join(replica, "packs", orphan)
	content, err = os.ReadFile(corrupt)
	if err != nil {
		t.Fatal(err)
	}
	content[len(content)-1] ^= 1
	if err := os.WriteFile(corrupt, content, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("replica", "verify"); err == nil || !strings.Contains(err.Error(), "read pack") {
		t.Fatalf("replica verification accepted corrupted data: %v", err)
	}
	if _, err := os.Stat(filepath.Join(replica, "health", "integrity-failure")); !os.IsNotExist(err) {
		t.Fatalf("read-only replica verification wrote an integrity marker: %v", err)
	}

}
