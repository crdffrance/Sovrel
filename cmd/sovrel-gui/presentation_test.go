package main

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
)

func TestBackupProgressPresentation(t *testing.T) {
	progress := app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Done: 45, Total: 100, Estimated: true, Stats: model.Stats{Files: 46, ProcessedBytes: 45}}
	if text, value, known := progressPresentation(progress); !known || value != .45 || !strings.Contains(text, "46 files") || !strings.Contains(text, "of about 100 B") {
		t.Fatalf("backup progress: %q %v %v", text, value, known)
	}
	if _, value, known := progressPresentation(app.OperationProgress{Phase: app.PhaseVerify, Done: 24, Total: 24}); !known || value >= 1 {
		t.Fatalf("phase completion showed total success: %v %v", value, known)
	}
	if _, _, known := progressPresentation(app.OperationProgress{Phase: app.PhaseRestore}); known {
		t.Fatal("unknown total showed a percentage")
	}
}

func TestProgressPanelFollowsBackupAndVerification(t *testing.T) {
	u := testDesktop(t)
	u.busy = true
	u.operationPanel.Show()
	u.onOperationProgress(app.OperationProgress{Phase: app.PhaseBackup, Job: "documents", Done: 45, Total: 100})
	fyne.DoAndWait(func() {})
	if u.progress.Hidden || u.progress.Value != .45 || !u.indeterminate.Hidden {
		t.Fatal("backup progress bar did not update")
	}
	u.onOperationProgress(app.OperationProgress{Phase: app.PhaseVerify})
	fyne.DoAndWait(func() {})
	if !u.progress.Hidden || u.indeterminate.Hidden || !strings.Contains(u.progressText.Text, "Verifying repository") {
		t.Fatal("verification stage not reflected in panel")
	}
	u.indeterminate.Stop()
}

func TestOverviewSummaries(t *testing.T) {
	if got := friendlyOperationResult("{\"Job\":\"documents\",\"Snapshot\":\"abc\",\"Stats\":{\"files\":1737,\"uploaded_content_bytes\":1048576}}\nINFO[0009] Backup completed successfully.\n"); got != "documents saved · 1737 files · 1.0 MiB uploaded" {
		t.Fatalf("backup result: %q", got)
	}
}

func TestSnapshotNamesUseFolderNames(t *testing.T) {
	sources := []app.DesktopSource{{Job: "fs-documents-a1b2c3d4", Path: "/home/alex/Documents"}, {Job: "fs-documents-12345678", Path: "/mnt/archive/Documents"}, {Job: "fs-photos-87654321", Path: "/home/alex/Photos"}}
	for job, want := range map[string]string{"fs-photos-87654321": "Photos", "fs-documents-a1b2c3d4": "/home/alex/Documents", "database": "database"} {
		if got := snapshotJobLabel(job, sources); got != want {
			t.Errorf("%q: %q != %q", job, got, want)
		}
	}
	if got := snapshotJobLabel("fs-photos-87654321", nil); got != "photos" {
		t.Fatalf("removed source: %q", got)
	}
}
