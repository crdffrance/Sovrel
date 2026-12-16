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
	opts := PlanControls{time.Now().UTC().Truncate(time.Second).Add(time.Hour), true, true, true, 22, true}
	must(SetPlanControls(file, opts))
	alerts := AlertSettings{TelegramToken: "1234:TemporaryPrivateKey", TelegramChat: "-123", Summary: "weekly"}
	must(SavePlanAlerts(file, AlertSettings{}, alerts))
	if SavePlanAlerts(file, AlertSettings{}, AlertSettings{}) == nil {
		t.Fatal("overwrote a concurrent edit")
	}
	if SavePlanAlerts(file, alerts, AlertSettings{Webhook: "http://example.test"}) == nil {
		t.Fatal("accepted invalid alert settings")
	}
	stored, e := PlanAlertSettings(file)
	must(e)
	if stored != alerts {
		t.Fatal("alert settings changed")
	}
	must(run("template", "export"))
	if strings.Contains(output.String(), "TemporaryPrivateKey") {
		t.Fatal("template contains alert credentials")
	}
	must(SavePlanAlerts(file, alerts, AlertSettings{}))
	history, e := ReadInsights(file)
	must(e)
	if history.Controls != opts {
		t.Fatalf("controls: %+v", history.Controls)
	}
	must(run("agent", "schedule", "--watch-path", path("docs/n1")))
	watched, e := readConfig(file)
	must(e)
	if len(watched.WatchPaths) != 1 || watched.WatchPaths[0] != path("docs/n1") {
		t.Fatal("missing trigger filter")
	}
	if run("agent", "schedule", "--watch-path", path("elsewhere")) == nil {
		t.Fatal("accepted trigger outside sources")
	}
	must(run("agent", "schedule", "--watch-path=", "--pause", "0", "--adaptive=false", "--quiet=false", "--watch-changes=false", "--on-reconnect=false", "--limit-mib", "0"))
	if run("agent", "schedule", "--limit-mib", "-2") == nil {
		t.Fatal("invalid limit accepted")
	}
	must(run("template", "export"))
	tpl := path("portable.yaml")
	if strings.Contains(output.String(), "secret") || strings.Contains(output.String(), "repo") || strings.Contains(output.String(), "docs") {
		t.Fatal("nonportable data exported")
	}
	must(os.WriteFile(tpl, bytes.ReplaceAll(output.Bytes(), []byte("6h"), []byte("4h")), 0600))
	portable, e := ExportSchedule(file)
	must(e)
	preview, apply, e := PreviewSchedule(file, strings.ReplaceAll(portable, "6h", "8h"))
	must(e)
	if !strings.Contains(preview, "8h") {
		t.Fatal("missing preview")
	}
	must(run("template", "import", tpl))
	check, e := readConfig(file)
	must(e)
	if check.BackupInterval != "6h" {
		t.Fatal("preview edited config")
	}
	must(run("template", "import", tpl, "--apply"))
	if apply() == nil {
		t.Fatal("stale clipboard preview replaced an updated schedule")
	}
	state, e := ReadDesktopPlan(file)
	must(e)
	source := state.Sources[0]
	if SaveSourceExclusions(file, source, []string{"../bad"}) == nil {
		t.Fatal("accepted invalid exclusion")
	}
	must(SaveSourceExclusions(file, source, []string{"**/*.tmp"}))
	if SaveSourceExclusions(file, source, nil) == nil {
		t.Fatal("stale editor could clear exclusions")
	}
	state, e = ReadDesktopPlan(file)
	must(e)
	if len(state.Sources[0].Exclude) != 1 || state.Sources[0].Exclude[0] != "**/*.tmp" {
		t.Fatal("missing exclusion")
	}
	must(SaveSourceExclusions(file, state.Sources[0], nil))
	check, e = readConfig(file)
	must(e)
	if check.BackupInterval != "4h" || check.LocalVault != c.LocalVault {
		t.Fatal("invalid import")
	}
	must(os.WriteFile(tpl, []byte("format: sovrel-schedule-1\nsecret_file: fake\n"), 0600))
	if run("template", "import", tpl, "--apply") == nil {
		t.Fatal("unexpected template key")
	}
	must(run("backup", "test"))
	must(run("audit"))
	if !strings.Contains(output.String(), "backup") || !strings.Contains(output.String(), "complete") {
		t.Fatal(output.String())
	}
	logPath := auditPath(c, v)
	originalLog, e := os.ReadFile(logPath)
	must(e)
	bad := bytes.Clone(originalLog)
	bad[len(bad)-1] ^= 1
	must(os.WriteFile(logPath, bad, 0600))
	if run("audit") == nil {
		t.Fatal("tampered audit accepted")
	}
	must(os.WriteFile(logPath, originalLog, 0600))
	h := DesktopHistory{ConfigPath: file}
	points, e := h.Snapshots(ctx)
	must(e)
	if len(points) != 1 {
		t.Fatal(len(points))
	}
	original := points[0]
	outputFile := path("docs/n51")
	if e = run("restore", original.ID, "--path", "docs/n51", "--save-as", outputFile); !errors.Is(e, os.ErrExist) {
		t.Fatal("did not preserve conflicting file", e)
	}
	must(run("restore", original.ID, "--path", "docs/n51", "--save-as", outputFile, "--keep-both"))
	recovered, e := os.ReadFile(outputFile + " (restored 1)")
	must(e)
	if string(recovered) != "important" {
		t.Fatal("recovered file mismatch")
	}
	must(os.Remove(outputFile + " (restored 1)"))
	if run("restore", original.ID, "--path", "docs", "--save-as", path("unexpected")) == nil {
		t.Fatal("saved directory as file")
	}
	must(run("search", "docs/n51", "--all-plans"))
	if !strings.Contains(output.String(), original.ID) || !strings.Contains(output.String(), "docs/n51") {
		t.Fatal(output.String())
	}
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
	h2, err := ReadInsights(file)
	must(err)
	if len(h2.Pinned) != 1 || h2.Pinned[0] != original.ID {
		t.Fatalf("missing protective pin: %v", h2.Pinned)
	}
	must(run("retention", "pause"))
	if err := run("prune", "--apply"); err == nil || !strings.Contains(err.Error(), "emergency hold") {
		t.Fatal(err)
	}
	must(run("prune", "--dry-run"))
	must(run("retention", "resume"))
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
	if e := AddReplica(ctx, file, DesktopSetup{RepositoryType: "local", LocalPath: path("docs")}, "", 0); e == nil {
		t.Fatal("replica inside source accepted")
	}
	second := t.TempDir()
	must(AddReplica(ctx, file, DesktopSetup{RepositoryType: "local", LocalPath: second}, "", 0))
	must(run("replica", "verify", "--expect", original.ID))
	testReadOnlyVolume(t, DesktopHistory{ConfigPath: file, FromReplica: true}, original.ID)
	must(run("backup", "test"))
	must(run("replica", "verify"))
	// Keep the entire primary offline for the listing, GUI and CLI restores.
	must(os.Rename(path("repo"), path("unplugged")))
	if run("--replica", "backup", "test") == nil {
		t.Fatal("mutable replica operation allowed")
	}
	must(run("--replica", "snapshots"))
	if !strings.Contains(output.String(), original.ID) {
		t.Fatal("missing retained point")
	}
	must(run("--replica", "restore", original.ID, "--to", path("secondary-cli")))
	reader := DesktopHistory{ConfigPath: file, FromReplica: true}
	pointsFromReplica, e := reader.Snapshots(ctx)
	must(e)
	if len(pointsFromReplica) == 0 {
		t.Fatal("missing second copy")
	}
	must(reader.RestoreOffline(ctx, original.ID, "docs/n1", path("secondary-gui")))
	for _, folder := range []string{"secondary-cli", "secondary-gui"} {
		got, e := os.ReadFile(path(folder + "/docs/n1"))
		must(e)
		if string(got) != "important" {
			t.Fatal("incorrect replica restore")
		}
	}
	if _, e = os.Stat(path("repo")); !os.IsNotExist(e) {
		t.Fatal("primary touched")
	}
	must(os.Rename(path("unplugged"), path("repo")))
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

func TestPendingWatchAfterRestart(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(file, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	state := daemonState{PendingChanges: now.Add(-time.Minute * 2)}
	if err := saveDaemonState(dir, state); err != nil {
		t.Fatal(err)
	}
	saved, err := readDaemonState(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{CacheDir: dir, WatchChanges: true, BackupInterval: "6h"}
	info, _ := os.Stat(file)
	var triggers backupTriggers
	defer triggers.stop()
	if !triggers.check(t.Context(), c, file, info, now, saved, newRunLog(io.Discard)) {
		t.Fatal("lost rescan request")
	}
	triggers.consume()
	saved.PendingChanges = time.Time{}
	if triggers.check(t.Context(), c, file, info, now, saved, newRunLog(io.Discard)) {
		t.Fatal("duplicated rescan request")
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

func TestQuietBackupIsScopedAndCancelable(t *testing.T) {
	c := Config{QuietBackup: true, RateHours: "22:00-07:00"}
	ctx := context.WithValue(t.Context(), scheduledTaskKey{}, true)
	now := time.Date(2026, 1, 1, 23, 0, 0, 0, time.Local)
	var opt model.Options
	if quietBackup(ctx, c, "restore", now, &opt) || quietBackup(t.Context(), c, "backup", now, &opt) || quietBackup(ctx, c, "backup", now.Add(8*time.Hour), &opt) || opt.PaceSource != nil {
		t.Fatal("quiet profile applied outside chosen scope")
	}
	if !quietBackup(ctx, c, "backup", now, &opt) || opt.PaceSource == nil {
		t.Fatal("night schedule ignored")
	}
	if err := opt.PaceSource(ctx, 16); err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err := opt.PaceSource(stopped, 1<<20); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCompareUniqueMoves(t *testing.T) {
	f := func(path, id string) model.Entry {
		return model.Entry{Path: path, Kind: "file", Size: 9, Chunks: []string{"start", id}}
	}
	a := model.Snapshot{Entries: []model.Entry{f("old", "content")}}
	b := model.Snapshot{Entries: []model.Entry{f("new", "content")}}
	check := func(want int) {
		d, e := compareEntries(t.Context(), a, b)
		if e != nil || d.Moved != want || d.Missing != 1-want || d.Added != len(b.Entries)-want {
			t.Fatal(d, e)
		}
	}
	check(1)
	b.SkippedLockedFiles = 1
	check(0)
	b.SkippedLockedFiles = 0
	b.Entries[0] = f("new", "other")
	check(0)
	b.Entries = []model.Entry{f("one", "content"), f("two", "content")}
	check(0)
	b.Entries = []model.Entry{f("old", "other"), f("new", "content")}
	if d, e := compareEntries(t.Context(), a, b); e != nil || d.Moved != 0 || d.Modified != 1 || d.Added != 1 {
		t.Fatal(d, e)
	}
}
