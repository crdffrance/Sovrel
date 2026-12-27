package main

import (
	"errors"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/vault"
)

func TestRestoreSafetyMessage(t *testing.T) {
	plain := restoreSafetyMessage(model.Snapshot{}, false)
	if !strings.Contains(plain, "readable in the destination") || !strings.Contains(plain, "will not overwrite existing files") {
		t.Fatalf("new restore did not explain its effects: %q", plain)
	}
	if strings.Contains(plain, "interrupted") || strings.Contains(plain, "partial") {
		t.Fatalf("new restore showed unrelated warnings: %q", plain)
	}
	partial := restoreSafetyMessage(model.Snapshot{SkippedLockedFiles: 1, SkippedSourceEntries: 2}, true)
	for _, expected := range []string{"interrupted restore", "partial", "3 source entries", "cannot be restored"} {
		if !strings.Contains(partial, expected) {
			t.Fatalf("resumed partial restore omitted %q: %q", expected, partial)
		}
	}
	if strings.Contains(partial, "will not overwrite existing files") {
		t.Fatalf("resumed restore claimed it uses an empty folder: %q", partial)
	}
}

func TestRestoreFilterDoesNotWidenSelection(t *testing.T) {
	u := testDesktop(t)
	r := u.restore
	r.selected = model.Snapshot{ID: "first"}
	r.entriesReady = true
	const file = "docs/Résumé.txt"
	r.entries = []app.RestoreEntry{{Path: file, Kind: "file", Size: 5}, {Path: "docs/second.txt", Kind: "file", Size: 7}}
	r.renderTree()
	r.destination.SetText(t.TempDir())
	r.fileFilter.SetText("RE\u0301SUME\u0301")
	if len(r.children["docs"]) != 1 || r.children["docs"][0] != file || !r.restore.Disabled() {
		t.Fatal("filter must expose the exact path and require a selection", r.children)
	}
	r.tree.Select(file)
	if r.restore.Disabled() {
		t.Fatal("highlighted file cannot be restored")
	}
	r.fileFilter.SetText("nothing")
	r.confirmRestore()
	if !r.restore.Disabled() || r.selectedPath != "" || u.window.Canvas().Overlays().Top() != nil {
		t.Fatal("hidden file could be restored")
	}
	r.fileFilter.SetText("")
	if !r.restore.Disabled() {
		t.Fatal("clearing filter selected whole backup")
	}
	r.tree.Select(file)
	test.Tap(r.addSelection)
	r.fileFilter.SetText("second")
	if r.restore.Disabled() || !r.selectedPaths[file] {
		t.Fatal("lost explicit selection on search")
	}
	r.tree.Select("docs/second.txt")
	test.Tap(r.addSelection)
	if len(r.selectedPaths) != 2 || !strings.Contains(r.selection.Text, "12 B") {
		t.Fatal("wrong selection", r.selection.Text)
	}
	test.Tap(r.addSelection)
	if len(r.selectedPaths) != 1 || r.restore.Disabled() {
		t.Fatal("deselect failed")
	}
	r.fileFilter.SetText("")
	r.tree.Select(file)
	test.Tap(r.addSelection)
	if !r.restore.Disabled() || r.clearSelection.Disabled() {
		t.Fatal("deselection silently switched to whole restore")
	}
	test.Tap(r.clearSelection)
	if r.restore.Disabled() || !strings.Contains(r.selection.Text, "Whole restore point") {
		t.Fatal("explicit whole restore unavailable")
	}
}

func TestRestoreCheckLanguages(t *testing.T) {
	old := desktopMessages
	defer func() { desktopMessages = old }()
	for _, language := range desktopLanguages {
		t.Run(language.code, func(t *testing.T) {
			messages, err := loadDesktopMessages(language.code)
			if err != nil {
				t.Fatal(err)
			}
			desktopMessages = messages
			u := testDesktop(t)
			u.window.Resize(fyne.NewSize(800, 600))
			data := Overview{Plan: "default", Config: "fixture", DesktopPlanState: app.DesktopPlanState{BackupInterval: "daily", DisplayName: "Documents"}}
			for _, running := range []bool{false, true} {
				data.AgentRunning = running
				u.renderOverview(data)
				u.window.Canvas().Content().Refresh()
				right := u.app.Driver().AbsolutePositionForObject(u.planSummary).X + u.planSummary.Size().Width
				if right > u.window.Canvas().Size().Width {
					t.Errorf("plan cards extend beyond the window: %v", right)
				}
			}
			f := u.newRestoreCheckForm(true)
			if !f.start.Disabled() || !f.phrase.Visible() || f.method.selectedKey() != "Secret phrase" {
				t.Fatal("empty phrase accepted")
			}
			f.phrase.SetText(strings.Repeat("é", 23))
			if !f.start.Disabled() {
				t.Fatal("counted bytes instead of characters")
			}
			f.phrase.SetText(strings.Repeat("é", 24))
			if f.start.Disabled() {
				t.Fatal("valid phrase rejected")
			}
			f.method.SetSelected("Recovery kit")
			if f.phrase.Text != "" || !f.start.Disabled() || f.phrase.Visible() {
				t.Fatal("previous phrase retained")
			}
			f.kit.SetText("relative")
			if !f.start.Disabled() {
				t.Fatal("relative recovery kit accepted")
			}
			f.kit.SetText(t.TempDir())
			if f.start.Disabled() {
				t.Fatal("absolute kit path rejected")
			}
			f.method.SetSelected("Local vault")
			if f.kit.Text != "" || f.start.Disabled() {
				t.Fatal("local vault must not require a kit")
			}
			f.second.SetChecked(true)
			if f.method.selectedKey() != "Secret phrase" || !f.start.Disabled() || len(f.method.Options) != 2 {
				t.Fatal("replica can use local vault")
			}
			f.second.SetChecked(false)
			if len(f.method.Options) != 3 {
				t.Fatal("vault option lost")
			}
			for _, failure := range []error{maint.ErrDrillMissing, maint.ErrDrillPartial, errors.Join(maint.ErrDrillMissing, maint.ErrDrillPartial), vault.ErrRecoveryMismatch, vault.ErrPhraseRecoveryUnavailable, app.ErrDesktopRecoveryKit} {
				hint := actionFailureHint("Test my restore", errors.Join(failure))
				if hint == "" || hint == tr("Open Activity for the error and try again after fixing it.") {
					t.Fatalf("unhelpful message for %v", failure)
				}
				if messages != nil {
					desktopMessages = nil
					english := actionFailureHint("Test my restore", failure)
					desktopMessages = messages
					if hint == english {
						t.Fatalf("untranslated %s", hint)
					}
				}
			}
			if !strings.Contains(tr("64-character repository fingerprint"), "64") {
				t.Error("wrong fingerprint length")
			}
			if tr("Secret phrase") == tr("Recovery kit") || tr("Recovery kit") == tr("Local vault") || tr("Secret phrase") == tr("Local vault") {
				t.Error("ambiguous selector")
			}
		})
	}
}

func TestRestoreRefreshFailureClearsHistory(t *testing.T) {
	u := testDesktop(t)
	u.tabs.OnSelected = nil
	u.tabs.SelectIndex(restoreView)
	u.window.Resize(fyne.NewSize(800, 600))
	u.window.Show()
	r := u.restore
	top := func() float32 { return u.app.Driver().AbsolutePositionForObject(r.dateFilter).Y }
	point := model.Snapshot{ID: "first"}
	r.selected = point
	r.loaded = true
	r.setSnapshots([]model.Snapshot{point})
	r.filterSnapshots()
	r.entriesReady = true
	r.destination.SetText(t.TempDir())
	before := top()
	r.historyFailed(errors.New("synthetic read error"))
	if r.loaded || r.entriesReady || len(r.filtered) != 0 || len(r.snapshots) != 0 || r.selected.ID != "" || !r.restore.Disabled() {
		t.Fatal("stale point still selectable after failed refresh")
	}
	if !strings.Contains(u.activityLog.Text, "synthetic read error") || strings.Contains(r.message.Text, "synthetic read error") {
		t.Fatal("keep diagnostic details in Activity, outside the list header")
	}
	if r.message.Hidden || top()-before < r.message.MinSize().Height {
		t.Fatalf("restore message overlaps history: starting y=%v after error y=%v height=%v", before, top(), r.message.MinSize().Height)
	}
	r.setMessage("")
	if top() != before {
		t.Fatalf("history did not return after dismissing message: %v vs %v", top(), before)
	}
}

func TestInformativeOmissions(t *testing.T) {
	s := app.DesktopPlanState{Omission: "info", SkippedSourceEntries: 1}
	if !informativeOmissions(s) {
		t.Fatal("informational omission")
	}
	for _, kind := range []string{"access", "locked", ""} {
		s.Omission = kind
		if informativeOmissions(s) {
			t.Fatal(kind)
		}
	}
	s.Omission = "info"
	s.SkippedLockedFiles = 1
	if informativeOmissions(s) {
		t.Fatal("mixed omissions")
	}
}
