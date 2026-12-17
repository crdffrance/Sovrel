package main

import (
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
)

func TestMotionPreferenceAndVisibility(t *testing.T) {
	defer quietControls.Store(quietControls.Load())
	u := testDesktop(t)
	picker := u.motionSelect()
	if picker.SelectedIndex() != 0 {
		t.Fatal("unexpected default")
	}
	u.indeterminate.Show()
	if u.indeterminate.loop == nil {
		t.Fatal("no waiting animation")
	}
	picker.SetSelectedIndex(1)
	if u.indeterminate.loop != nil || u.level() != motionReduced || !u.indeterminate.Running() {
		t.Fatal("reduced motion should keep a static waiting indicator")
	}
	picker.SetSelectedIndex(2)
	u.presentProgress(app.OperationProgress{Phase: app.PhaseBackup, Done: 62, Total: 100}, time.Now())
	if u.progress.loop != nil || u.progress.tween != nil || u.progress.counter.Text != "62%" || motionPreference(u.app.Preferences()) != motionOff {
		t.Fatal("disabled motion did not follow real progress")
	}
	picker.SetSelectedIndex(0)
	if u.progress.loop == nil {
		t.Fatal("animation was not resumed")
	}
	u.windowHidden = true
	u.syncMotion()
	if u.progress.loop != nil {
		t.Fatal("hidden window is still animating")
	}
	u.windowHidden = false
	u.fx.systemReduced = true
	u.syncMotion()
	if u.level() != motionOff || u.progress.loop != nil {
		t.Fatal("system setting ignored")
	}
	u.progress.Hide()
	if len(u.fx.bars) != 0 {
		t.Fatal("hidden bar was retained")
	}
}
func TestChartSamplesAndOperationBoundaries(t *testing.T) {
	u := testDesktop(t)
	now := time.Now()
	p := app.OperationProgress{Phase: app.PhaseBackup, Job: "one", Total: 1000}
	u.presentProgress(p, now)
	p.Done = 300
	p.Stats = model.Stats{UploadedBytes: 30, ReadBytes: 160, ReusedBytes: 140}
	u.presentProgress(p, now.Add(time.Second))
	c := u.fx.manual
	rates, peak := c.history.window()
	if c.view.Hidden || rates[59] != 300 || peak != 300 || c.send != 30 || c.readSpeed != 160 || !strings.Contains(c.details.Text, "reused") {
		t.Fatal(c.details.Text, rates, peak)
	}
	c.plot(now.Add(60*time.Second), 60)
	rates, _ = c.history.window()
	if rates[0] != 300 || rates[59] != 60 || rates[15] != 0 {
		t.Fatal("gap not preserved", rates)
	}
	c.plot(now.Add(61*time.Second), 30)
	_, peak = c.history.window()
	if peak != 60 {
		t.Fatal("stale peak")
	}
	p.Job = "two"
	u.presentProgress(p, now.Add(62*time.Second))
	if !c.view.Hidden || c.send != 0 || c.readSpeed != 0 {
		t.Fatal("carried samples across jobs")
	}
	u.presentProgress(app.OperationProgress{Phase: app.PhaseCommit}, now.Add(63*time.Second))
	if c.phase != "" || !u.progress.Hidden || !u.indeterminate.Running() {
		t.Fatal("commit should be indeterminate")
	}
	u.indeterminate.Hide()
}
func TestMotionTaskIndicators(t *testing.T) {
	u := testDesktop(t)
	art, err := buildTrayArtwork(appIcon())
	if err != nil {
		t.Fatal(err)
	}
	var tip, icon string
	tray := &backupTray{ready: true, frame: -1, trayArtwork: art, idle: fyne.NewStaticResource("idle", nil), setIcon: func(i fyne.Resource) { icon = i.Name() }, setText: func(s string) { tip = s }}
	u.tray = tray
	tray.setOperation("Restore")
	tray.setDetail("Work", app.OperationProgress{Phase: app.PhaseRestore, BytesDone: 4, BytesTotal: 8}, 10, time.Now())
	if !strings.Contains(tip, "50%") || !strings.Contains(icon, "Restore") {
		t.Fatal(tip, icon)
	}
	tray.manualAttention = true
	tray.setOperation(fullVerification)
	if !strings.Contains(icon, "Verify") || !strings.Contains(tip, "Needs attention") {
		t.Fatal(tip, icon)
	}
	tray.manualAttention = false
	tray.setOperation("")
	if tip != trayIdleText || icon != "idle" {
		t.Fatal(tip, icon)
	}
}
func TestNoticeAndRestoreSizes(t *testing.T) {
	u := testDesktop(t)
	r := u.restore
	r.entriesReady = true
	r.entries = []app.RestoreEntry{{Path: "photos/a", Kind: "file", Size: 20}, {Path: "photos/notes/b", Kind: "file", Size: 10}, {Path: "other", Kind: "file", Size: 99}}
	r.selectedPaths = map[string]bool{"photos": true, "photos/notes": true, "photos/a": true}
	r.showSelection()
	if !strings.Contains(r.selection.Text, "30 B") {
		t.Fatal("double-counted selection", r.selection.Text)
	}
	u.showResult(activityResult{Outcome: "Completed", Operation: "Backup", Plan: "Sample"}, "1s")
	if u.fx.notice.view.Hidden || u.fx.notice.mark.symbol != "ok" {
		t.Fatal("missing success")
	}
	u.fx.notice.hide()
	if !u.fx.notice.view.Hidden || u.fx.notice.expires != nil {
		t.Fatal("notice timer not retired")
	}
	u.windowHidden = true
	u.showResult(activityResult{Outcome: "Completed"}, "")
	if !u.fx.notice.view.Hidden {
		t.Fatal("unexpected background notice")
	}
}
func TestRestoreNoticeOpensOnlyItsOwnFolder(t *testing.T) {
	u := testDesktop(t)
	n := u.fx.notice
	event := activityResult{Outcome: "Completed", Operation: "Restore"}
	u.showResult(event, "")
	if n.action.Text != tr("Activity") {
		t.Fatal("offered a folder without a restore destination")
	}
	calls := 0
	u.restore.openResult.OnTapped = func() { calls++ }
	u.restore.openResult.Show()
	u.showResult(event, "")
	if n.action.Text != tr("Open folder") || n.action.OnTapped == nil {
		t.Fatal("missing direct access to restored folder")
	}
	open := n.action.OnTapped
	u.restore.openResult.OnTapped = func() { t.Error("opened a different restore") }
	u.privacy.locked = true
	open()
	if calls != 0 {
		t.Fatal("opened while locked")
	}
	u.privacy.locked = false
	open()
	open()
	if calls != 1 || !n.view.Hidden {
		t.Fatal("notice should open the original folder once")
	}
	u.showResult(event, "")
	stale := n.action.OnTapped
	u.showResult(activityResult{Outcome: "Completed", Operation: "Backup"}, "")
	stale()
	if n.action.Text != tr("Activity") || n.view.Hidden {
		t.Fatal("previous action affected a later notice")
	}
	n.hide()
}

func TestMotionWizard(t *testing.T) {
	u := testDesktop(t)
	u.showWizard("", false)
	w := u.wizard
	w.render(2)
	w.phrase.SetText(strings.Repeat("x", 36))
	weak, _ := phraseFeedback(w.phrase.Text)
	varied, _ := phraseFeedback("A long example with multiple words and digits 87")
	if varied <= weak || w.steps.Value != 1 {
		t.Fatal("phrase meter or step")
	}
	w.confirm.SetText(w.phrase.Text)
	w.cipher.SetSelected("Off (no file encryption)")
	w.cipher.SetSelected("XChaCha20-Poly1305")
	w.cipher.SetSelected("Off (no file encryption)")
	if w.phrase.Text != "" || w.confirm.Text != "" {
		t.Fatal("phrase retained")
	}
	w.dialog.Hide()
	if len(u.fx.bars) != 0 {
		t.Fatal("active bars remained after close")
	}
}

func TestScheduledSQLProgressDetails(t *testing.T) {
	testDesktop(t)
	c := newSpeedChart()
	p := app.AgentBackupProgress{Phase: app.PhaseBackup, Job: "billing", SQLExported: 12 << 20, Done: 9 << 20, Reused: 4 << 20, Saved: 2 << 20, Uploaded: 3 << 20}
	ev := p.Operation()
	text, _, _ := progressPresentation(ev)
	if !strings.Contains(text, "SQL export 12") || strings.Contains(text, "0 files") {
		t.Fatal(text)
	}
	c.update(ev, time.Now(), 0, false)
	for _, key := range []string{"queued", "reused", "Compression saved"} {
		if !strings.Contains(c.details.Text, key) || c.view.Hidden {
			t.Fatal(c.details.Text)
		}
	}
}
