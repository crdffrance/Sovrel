package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

func TestAutonomyAndIndependentRecovery(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	path := func(name string) string { return filepath.Join(tmp, name) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(path("docs"), 0700))
	for n := range 120 {
		must(os.WriteFile(path(fmt.Sprintf("docs/n%d", n)), []byte("important"), 0600))
	}
	phrase := "test phrase with over twenty four characters"
	must(os.WriteFile(path("secret"), []byte(phrase+"\n"), 0600))
	must(vault.Keygen(path("private.json"), path("public")))
	file := path("config.yaml")
	cfg := fmt.Sprintf("host: test\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_mode: phrase\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackup_interval: 6h\nbackups:\n  - name: test\n    roots: [{name: docs, path: %q}]\n", path("repo"), path("vault"), path("secret"), path("public"), path("cache"), path("docs"))
	must(os.WriteFile(file, []byte(cfg), 0600))
	must(privatefile.Restrict(file, 0600))
	must(privatefile.Restrict(path("secret"), 0600))
	var output bytes.Buffer
	run := func(args ...string) error {
		output.Reset()
		return Run(ctx, append([]string{"--config", file}, args...), &output, io.Discard)
	}
	must(run("init"))
	c, e := readConfig(file)
	must(e)
	v, e := vault.Load(c.LocalVault, c.SecretFile)
	must(e)
	must(os.WriteFile(path("fingerprint.txt"), []byte(v.Fingerprint()+"\n"), 0600))
	must(privatefile.Restrict(path("fingerprint.txt"), 0600))
	opts := PlanControls{time.Now().UTC().Truncate(time.Second).Add(time.Hour), true, true, true, 22}
	must(SetPlanControls(file, opts))
	history, e := ReadInsights(file)
	must(e)
	if history.Controls != opts {
		t.Fatalf("controls: %+v", history.Controls)
	}
	must(run("agent", "schedule", "--pause", "0", "--adaptive=false", "--watch-changes=false", "--on-reconnect=false", "--limit-mib", "0"))
	if run("agent", "schedule", "--limit-mib", "-2") == nil {
		t.Fatal("invalid limit accepted")
	}
	must(run("backup", "test"))
	h := DesktopHistory{ConfigPath: file}
	points, e := h.Snapshots(ctx)
	must(e)
	if len(points) != 1 {
		t.Fatal(len(points))
	}
	original := points[0]
	for n := range 50 {
		must(os.Remove(path(fmt.Sprintf("docs/n%d", n))))
	}
	must(os.WriteFile(path("docs/n51"), []byte("new data"), 0600))
	must(run("backup", "test"))
	history, e = ReadInsights(file)
	must(e)
	if len(history.Alerts) != 1 || len(history.Days) != 1 || history.Days[0].Points != 2 || history.Days[0].Reused == 0 || history.Controls != (PlanControls{}) {
		t.Fatalf("history: %+v", history)
	}
	var alert string
	for id := range history.Alerts {
		alert = id
	}
	must(run("backup", "test"))
	if e = run("prune", "--apply"); e == nil || !strings.Contains(e.Error(), "Cleanup paused") {
		t.Fatalf("cleanup: %v", e)
	}
	must(run("prune", "--dry-run"))
	if !strings.Contains(output.String(), alert) {
		t.Fatal(output.String())
	}
	if run("retention", "acknowledge", original.ID) == nil {
		t.Fatal("unflagged point accepted")
	}
	must(run("retention", "acknowledge", alert))
	must(run("prune", "--dry-run"))
	if strings.Contains(output.String(), "Cleanup paused") {
		t.Fatal(output.String())
	}
	d, e := h.Compare(ctx, original.ID, alert)
	must(e)
	if d.Missing != 50 || d.Modified != 1 {
		t.Fatalf("diff: %+v", d)
	}
	data, e := h.Preview(ctx, original.ID, "docs/n51")
	must(e)
	if string(data) != "important" {
		t.Fatal("preview")
	}
	if _, e = h.Preview(ctx, alert, "docs"); e == nil {
		t.Fatal("directory preview")
	}
	versions, e := h.FileVersions(ctx, original, "docs/n51")
	must(e)
	if len(versions) != 3 {
		t.Fatal(len(versions))
	}
	restoreCtx, stop := context.WithCancel(ctx)
	defer stop()
	restoreCtx = WithOperationProgress(restoreCtx, func(p OperationProgress) {
		if p.Phase == PhaseRestore && p.BytesDone > 0 {
			stop()
		}
	})
	e = Run(restoreCtx, []string{"--config", file, "restore", original.ID, "--to", path("result"), "--workers", "1"}, io.Discard, io.Discard)
	if !errors.Is(e, context.Canceled) {
		t.Fatalf("expected interruption: %v", e)
	}
	ticket, e := h.ResumeTicket()
	must(e)
	if ticket.Destination != path("result") || ticket.Snapshot != original.ID {
		t.Fatal(ticket)
	}
	must(run("restore", ticket.Snapshot, "--to", ticket.Destination))
	if _, e = h.ResumeTicket(); e == nil {
		t.Fatal("stale resume ticket")
	}
	data, e = os.ReadFile(path("result/docs/n1"))
	must(e)
	if string(data) != "important" {
		t.Fatal("restore")
	}
	must(run("verify", "--restore-drill"))
	history, e = ReadInsights(file)
	must(e)
	if len(history.Tests) == 0 || len(history.Alerts) != 0 {
		t.Fatal(history)
	}
	must(os.Rename(c.LocalVault, path("detached")))
	must(os.Rename(c.SecretFile, path("detached-secret")))
	if TestIndependentRestore(ctx, file, phrase+"bad", "") == nil {
		t.Fatal("wrong phrase accepted")
	}
	must(TestIndependentRestore(ctx, file, phrase, ""))
	must(TestIndependentRestore(ctx, file, "", tmp))
}
func TestReconnectPauseAndTransferCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "disk")
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{OnReconnect: true, BackupInterval: "6h", PauseUntil: time.Now().Add(time.Hour)}
	c.Repository.LocalPath = path
	now := time.Now()
	state := daemonState{PID: 4}
	if next, _ := scheduledBackupStatus(now, state, c); !next.Equal(c.PauseUntil) {
		t.Fatal(next)
	}
	var trg backupTriggers
	check := func() bool { return trg.check(t.Context(), c, dir, info, now, state, newRunLog(io.Discard)) }
	if check() {
		t.Fatal("absent destination")
	}
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(path, "repo"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "repo", "recovery-v1"), []byte("header"), 0600); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Stat(dir)
	trg.info = info
	if !check() || check() {
		t.Fatal("expected one trigger")
	}
	p := transferPacer{rate: 1}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(p.wait(ctx, 1024), context.Canceled) {
		t.Fatal("cancellation lost")
	}
	if maint.RestoreSelectionKey([]string{"b", "a", "b"}) != maint.RestoreSelectionKey([]string{"a", "b"}) {
		t.Fatal("unstable selection")
	}
}

func TestSourceChangeEvents(t *testing.T) {
	dir := t.TempDir()
	c := Config{Jobs: []model.Job{{Name: "watch", Roots: []model.Root{{Path: dir}}}}}
	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchSources(ctx, c, filepath.Join(dir, "config.yaml"), events, newRunLog(io.Discard))
	}()
	defer func() { cancel(); <-done }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	timeout := time.NewTimer(6 * time.Second)
	defer timeout.Stop()
	for i := 0; ; i++ {
		select {
		case <-events:
			return
		case <-done:
			t.Fatal("watcher exited before receiving an event")
		case <-timeout.C:
			t.Fatal("no filesystem notification")
		case <-tick.C:
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("watch"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
