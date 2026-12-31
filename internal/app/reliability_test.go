package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
	"strings"
	"testing"
)

func TestDisasterAndRepair(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string, data []byte) {
		t.Helper()
		must(os.WriteFile(p, data, 0600))
		must(privatefile.Restrict(p, 0600))
	}
	read := func(p string) []byte { t.Helper(); b, err := os.ReadFile(p); must(err); return b }
	must(os.Mkdir(path("docs"), 0700))
	name := "Résumé [2026] + Ω.txt"
	write(path("docs/"+name), []byte("recovery test"))
	phrase := "a disposable recovery test phrase"
	write(path("secret"), []byte(phrase+"\n"))
	must(vault.Keygen(path("private.json"), path("public")))
	file := path("config.yaml")
	write(file, []byte(fmt.Sprintf("host: test\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_mode: phrase\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups:\n  - name: test\n    roots: [{name: docs, path: %q}]\n", path("repo"), path("vault"), path("secret"), path("public"), path("cache"), path("docs"))))
	var out bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		return Run(ctx, append([]string{"--config", file}, args...), &out, io.Discard)
	}
	must(run("init"))
	must(run("backup", "--all"))
	lockData := read(path("repo/control/lock-v1"))
	must(run("--read-only", "--phrase-file", path("secret"), "snapshots"))
	must(run("--read-only", "--phrase-file", path("secret"), "restore", "latest", "--to", path("cold-restore")))
	if !bytes.Equal(lockData, read(path("repo/control/lock-v1"))) || string(read(path("cold-restore/docs/"+name))) != "recovery test" {
		t.Fatal("read-only restore changed the lock or returned wrong data")
	}
	if run("--read-only", "snapshots") == nil || run("--read-only", "--phrase-file", path("secret"), "backup", "--all") == nil || run("--read-only", "--phrase-file", path("secret"), "restore", "latest", "--to", path("repo/nested")) == nil {
		t.Fatal("unsafe read-only mode")
	}
	if SetRecoveryChecks(file, true, false) == nil {
		t.Fatal("repair without a replica")
	}
	if err := AddReplica(ctx, file, DesktopSetup{RepositoryType: "local", LocalPath: path("copy")}, "", 0); err == nil {
		t.Fatal("replica within configuration directory")
	}
	must(AddReplica(ctx, file, DesktopSetup{RepositoryType: "local", LocalPath: t.TempDir()}, "", 0))
	cfg, e := readConfig(file)
	must(e)
	v, e := vault.Load(path("vault"), path("secret"))
	must(e)
	write(path("fingerprint.txt"), []byte(v.Fingerprint()+"\n"))
	must(run("verify", "--full"))
	list := func(prefix string) string {
		t.Helper()
		objects, err := os.ReadDir(path("repo/" + prefix))
		must(err)
		for _, entry := range objects {
			if len(entry.Name()) == 64 {
				return prefix + "/" + entry.Name()
			}
		}
		t.Fatal("missing " + prefix)
		return ""
	}
	pack := list("packs")
	index := list("indexes")
	manifest := list("snapshots")
	commit := list("commits")
	original := read(path("repo/" + pack))
	damaged := bytes.Clone(original)
	damaged[len(damaged)-1] ^= 1
	write(path("repo/"+pack), damaged)
	coldErr := run("--read-only", "--phrase-file", path("secret"), "restore", "latest", "--to", path("damaged-restore"))
	if coldErr == nil || !strings.Contains(coldErr.Error(), "read pack") || strings.Contains(coldErr.Error(), "record integrity failure") {
		t.Fatalf("offline recovery should report only the damaged pack: %v", coldErr)
	}
	for _, file := range []string{"repo/health/integrity-failure", "damaged-restore/docs/" + name} {
		if _, err := os.Stat(path(file)); !os.IsNotExist(err) {
			t.Fatalf("unexpected file %s after failed offline recovery: %v", file, err)
		}
	}
	must(os.Remove(path("repo/" + manifest)))
	must(os.Remove(path("repo/" + commit)))
	must(run("verify", "--repair-preview"))
	if !strings.Contains(out.String(), "repairable_objects=3") || !bytes.Equal(read(path("repo/"+pack)), damaged) {
		t.Fatal(out.String())
	}
	replicaPack := filepath.Join(cfg.Replica.LocalPath, cfg.Replica.Prefix, pack)
	write(replicaPack, damaged)
	if run("verify", "--repair") == nil {
		t.Fatal("accepted corrupt second copy")
	}
	if _, err := os.Stat(path("repo/" + manifest)); !os.IsNotExist(err) {
		t.Fatal("partial mutation during failed scan")
	}
	write(replicaPack, original)
	must(run("verify", "--repair"))
	if !bytes.Equal(read(path("repo/"+pack)), original) {
		t.Fatal("pack not repaired")
	}
	must(os.Remove(path("repo/" + index)))
	must(os.Remove(path("repo/" + pack)))
	if run("verify", "--full") == nil {
		t.Fatal("failed to notice lost data")
	}
	must(SetRecoveryChecks(file, true, true))
	must(Run(context.WithValue(ctx, scheduledTaskKey{}, true), []string{"--config", file, "verify"}, io.Discard, io.Discard))
	insights, e := ReadInsights(file)
	must(e)
	if insights.PhraseTest.IsZero() {
		t.Fatal("no recovery phrase check")
	}
	must(run("restore", "latest", "--to", path("recovered")))
	if !bytes.Equal(read(path("recovered/docs/"+name)), read(path("docs/"+name))) {
		t.Fatal("wrong file after repair")
	}
	must(os.Rename(path("repo"), path("offline")))
	must(os.Rename(path("vault"), path("lost")))
	must(os.Rename(path("cache"), path("old-cache")))
	must(run("verify", "--disaster-drill", "--second-copy"))
	must(run("--identity", path("private.json"), "--fingerprint", v.Fingerprint(), "verify", "--disaster-drill", "--second-copy"))
	var events []OperationProgress
	tracked := WithOperationProgress(ctx, func(p OperationProgress) { events = append(events, p) })
	must(TestIndependentCopy(tracked, file, phrase, "", true))
	seenCheck, seenFiles := false, false
	for _, p := range events {
		if p.Job == "test" && p.Phase == PhaseRestoreCheck {
			seenCheck = true
		}
		if p.Job == "test" && p.Phase == PhaseRestore && p.Done > 0 && p.Done == p.Total {
			seenFiles = true
		}
	}
	if !seenCheck || !seenFiles {
		t.Fatalf("missing drill progress: %+v", events)
	}
	cancelled, stop := context.WithCancel(ctx)
	defer stop()
	cancelled = WithOperationProgress(cancelled, func(p OperationProgress) {
		if p.Phase == PhaseRestoreCheck {
			stop()
		}
	})
	if err := TestIndependentCopy(cancelled, file, phrase, "", true); !errors.Is(err, context.Canceled) {
		t.Fatalf("drill cancellation: %v", err)
	}
	events = nil
	if err := TestIndependentCopy(tracked, file, phrase+"wrong", "", true); !errors.Is(err, vault.ErrRecoveryMismatch) {
		t.Fatal("wrong phrase accepted")
	}
	for _, p := range events {
		if p.Phase == PhaseRestore || p.Phase == PhaseRestoreCheck {
			t.Fatal("restore began with wrong phrase")
		}
	}
	if run("verify", "--disaster-drill", "--repair") == nil {
		t.Fatal("accepted mixed verification modes")
	}
	if _, err := os.Stat(path("repo")); !os.IsNotExist(err) {
		t.Fatal("offline primary recreated")
	}
}

func TestNewDestinationBelowSourceAlias(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if e := os.Mkdir(real, 0700); e != nil {
		t.Fatal(e)
	}
	alias := filepath.Join(dir, "alias")
	if e := os.Symlink(real, alias); e != nil {
		t.Skip(e)
	}
	if !desktopPathInside(filepath.Join(alias, "new", "destination"), real) || !desktopPathInside(filepath.Join(real, "new"), alias) || desktopPathInside(filepath.Join(dir, "elsewhere"), real) {
		t.Fatal("inconsistent path alias handling")
	}
}
