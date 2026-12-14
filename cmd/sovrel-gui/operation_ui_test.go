package main

import (
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
)

func TestCopyActivityLogs(t *testing.T) {
	u := testDesktop(t)
	u.tabs.SelectIndex(activityView)
	clipboard := u.app.Clipboard()
	clipboard.SetContent("existing clipboard")
	if !u.copyLogsButton.Disabled() {
		t.Fatal("copy should be disabled before there are logs")
	}
	test.Tap(u.copyLogsButton)
	if clipboard.Content() != "existing clipboard" {
		t.Fatal("copying an empty log changed the clipboard")
	}

	u.log("Destination test · /données")
	if u.copyLogsButton.Disabled() {
		t.Fatal("session output alone should enable copy")
	}
	u.log(strings.Repeat("progress ", 4000))
	u.log("Verification started")
	if strings.Contains(u.activityLog.Text, "/données") {
		t.Fatal("the first log line should be outside the visible preview")
	}
	when := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	u.recordActivity(activityResult{When: when, Plan: "Photos", Operation: "Backup", Outcome: "Completed", Detail: "Restore point saved"})
	u.recordActivity(activityResult{When: when.Add(time.Hour), Plan: "Documents", Operation: "Scheduled backup", Outcome: needsAttentionOutcome, Detail: "File was locked\nRetry is scheduled"})
	test.Tap(u.copyLogsButton)
	report := clipboard.Content()
	for _, want := range []string{productName + " " + app.Version, "Recent operations", "Photos · Backup · Completed\nRestore point saved",
		"Documents · Scheduled backup · Needs attention\nFile was locked\nRetry is scheduled", "Session log", "Destination test · /données", "Verification started"} {
		if !strings.Contains(report, want) {
			t.Errorf("the clipboard export is missing %q", want)
		}
	}
	test.Tap(u.copyLogsButton)
	if !strings.Contains(clipboard.Content(), "Destination test · /données") {
		t.Fatal("copying the logs discarded the session history")
	}
}

func TestActionFailureHintDistinguishesSourceLocks(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"locked source", fmt.Errorf("scan files: %w", engine.ErrSourceFileLocked), "locked a source file"},
		{"unsupported source type", fmt.Errorf("scan files: %w", engine.ErrUnsupportedSourceType), "unsupported file type"},
		{"source permissions", &os.PathError{Op: "read", Path: "test.txt", Err: os.ErrPermission}, "Access was denied"},
		{"network failure", &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, "destination could not be reached"},
		{"unresolved SMB server", store.ErrSMBHostNotFound, "stable IP address"},
		{"repository busy", app.ErrRepositoryBusy, "Another operation is using this repository"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if hint := actionFailureHint("Backup", test.err); !strings.Contains(hint, test.want) {
				t.Fatalf("hint %q does not contain %q", hint, test.want)
			}
		})
	}
}

func TestNeedsAttentionUsesRedStatusAndTrayAlert(t *testing.T) {
	u := testDesktop(t)
	u.tray = &backupTray{}
	plan := app.PlanInfo{Name: "photos", LastError: "Backup failed"}
	u.dispatch(func() {
		u.renderPlans([]app.PlanInfo{plan})
		row := u.planRows.Objects[0].(*planRow)
		if markup := test.RenderObjectToMarkup(row.content); !strings.Contains(markup, "Needs attention") ||
			!strings.Contains(markup, `color="error"`) {
			t.Fatalf("the plan attention label is not red:\n%s", markup)
		}
		u.action("Backup", func() (string, error) { return "", os.ErrPermission })
	})
	waitDesktop(t, u, func() bool { return !u.busy })
	u.dispatch(func() {
		for _, label := range []*outcomeLabel{u.progressText, u.status} {
			if !strings.Contains(label.Text, needsAttentionOutcome) {
				t.Fatalf("missing attention text in %q", label.Text)
			}
			if markup := test.RenderObjectToMarkup(label.view); !strings.Contains(markup, `color="error"`) {
				t.Fatalf("the attention message is not rendered using the error color:\n%s", markup)
			}
			for _, variant := range []fyne.ThemeVariant{theme.VariantLight, theme.VariantDark} {
				got := label.view.Theme.Color(theme.ColorNameForeground, variant)
				if want := u.app.Settings().Theme().Color(theme.ColorNameError, variant); got != want {
					t.Fatalf("label color for theme %v = %v, want %v", variant, got, want)
				}
			}
		}
		if !u.tray.manualAttention {
			t.Fatal("a failed backup did not set the tray alert")
		}
		row := newSummaryRow()
		row.setOutcome("Backup · Needs attention", "Photos", needsAttentionOutcome)
		if got := row.primary.view.Theme.Color(theme.ColorNameForeground, theme.VariantLight); got != rgb(0xa13a43) {
			t.Errorf("activity row attention color = %v", got)
		}
		row.setOutcome("Backup · Completed", "Photos", "Completed")
		if got := row.primary.view.Theme.Color(theme.ColorNameForeground, theme.VariantLight); got != rgb(0x172b2b) {
			t.Errorf("a reused activity row kept its alert color: %v", got)
		}
		test.Tap(u.dismissOperation)
		if u.tray.manualAttention || !u.operationPanel.Hidden {
			t.Fatal("dismissing the failure did not clear the manual tray alert")
		}
	})
}

func TestStaleCompletePointNeedsAttention(t *testing.T) {
	u := testDesktop(t)
	config := "test-plan.yaml"
	u.lastComplete[config] = time.Now().Add(-3 * time.Hour)
	u.latestObserved[config] = true
	u.dispatch(func() {
		u.renderOverview(Overview{Config: config, Plan: "photos", DesktopPlanState: app.DesktopPlanState{BackupInterval: "1h", AgentRunning: true, Sources: []app.DesktopSource{{Path: "photos"}}}})
		if got := u.protectionStatus.Text; got != "Needs attention · Open the details below" {
			t.Fatalf("stale plan status = %q", got)
		}
		if got := u.protectionDetail.Text; !strings.Contains(got, "No recent complete restore point") {
			t.Fatalf("stale plan detail = %q", got)
		}
	})
}

func TestPartialRestoreShowsOmittedFiles(t *testing.T) {
	u := testDesktop(t)
	r := u.restore
	if !r.omittedFiles.Hidden {
		t.Fatal("an empty restore view should not show omissions")
	}
	r.selected = model.Snapshot{ID: "partial", SkippedLockedFiles: 1, SkippedLockedPaths: []string{"documents/in-use.txt"}}
	r.updateButtons()
	if r.omittedFiles.Hidden || !strings.Contains(r.snapshotText(r.selected), "Partial (1 locked item omitted)") {
		t.Fatal("partial restore point is not clearly marked")
	}
	test.Tap(r.omittedFiles)
	if button := journeyDialogButton(u.window.Canvas(), "Done"); button == nil {
		t.Fatal("omitted files dialog did not open")
	} else {
		test.Tap(button)
	}
	r.clearHistory()
	if !r.omittedFiles.Hidden {
		t.Fatal("clearing the restore points retained the previous omissions")
	}
}
