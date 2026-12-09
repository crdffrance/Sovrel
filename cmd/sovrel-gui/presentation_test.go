package main

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
)

func TestBackupProgressPresentation(t *testing.T) {
	line := "INFO[0012] Backup documents: 45%  8.4 GiB / ~18.9 GiB  843/~1737 files  uploaded 120.0 MiB (9.5 MiB/s)"
	if got := cleanOperationLine(line); strings.HasPrefix(got, "INFO[") || !strings.Contains(got, "45%") {
		t.Fatalf("progress text is not suitable for the interface: %q", got)
	}
	match := percentLine.FindStringSubmatch(line)
	if len(match) != 2 || match[1] != "45" {
		t.Fatalf("backup percentage not detected: %#v", match)
	}
	for _, other := range []string{"INFO[0013] Restore: 73% (17/23 files)", "INFO[0014] Verify: 80% (8/10 packs)"} {
		if match := percentLine.FindStringSubmatch(other); len(match) != 2 {
			t.Fatalf("operation percentage not detected: %q", other)
		}
	}
}

func TestProgressPanelFollowsBackupAndVerification(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	window := a.NewWindow("Sovrel")
	u := newDesktopUI(a, window)
	window.SetContent(u.content())
	u.busy = true
	u.operationPanel.Show()
	u.onOperationLine("INFO[0012] Backup documents: 45%  8.4 GiB / ~18.9 GiB  843/~1737 files")
	fyne.DoAndWait(func() {})
	if u.progress.Hidden || u.progress.Value != 0.45 || !u.indeterminate.Hidden {
		t.Fatalf("backup progress bar: hidden=%v value=%v indeterminate=%v", u.progress.Hidden, u.progress.Value, u.indeterminate.Hidden)
	}
	u.onOperationLine("INFO[0013] Verifying repository...")
	fyne.DoAndWait(func() {})
	if !u.progress.Hidden || u.indeterminate.Hidden || !strings.Contains(u.progressText.Text, "Verifying repository") {
		t.Fatalf("verification stage not reflected in progress panel")
	}
}

func TestOverviewSummaries(t *testing.T) {
	if got := parseSources("BACKUP NAME\tPATH\nDocuments\t/Users/alex/Documents\nPhotos\t/Users/alex/Pictures\n"); len(got) != 2 || got[1].path != "/Users/alex/Pictures" {
		t.Fatalf("folder list: %#v", got)
	}
	if got := statusFields("daemon=running pid=42\nbackup_interval=6h\nlast_error=network temporarily unavailable"); got["backup_interval"] != "6h" || got["last_error"] != "network temporarily unavailable" {
		t.Fatalf("agent state: %#v", got)
	}
	if got := friendlyOperationResult("{\"Job\":\"documents\",\"Snapshot\":\"abc\",\"Stats\":{\"files\":1737,\"uploaded_content_bytes\":1048576}}\nINFO[0009] Backup completed successfully.\n"); got != "documents saved · 1737 files · 1.0 MiB uploaded" {
		t.Fatalf("backup result: %q", got)
	}
}

func TestSnapshotNamesUseFolderNames(t *testing.T) {
	sources := "BACKUP NAME\tPATH\nfs-documents-a1b2c3d4\t/home/alex/Documents\nfs-documents-12345678\t/mnt/archive/Documents\nfs-photos-87654321\t/home/alex/Photos\n"
	if got := snapshotJobLabel("fs-photos-87654321", sources); got != "Photos" {
		t.Fatalf("simple folder label: %q", got)
	}
	if got := snapshotJobLabel("fs-documents-a1b2c3d4", sources); got != "/home/alex/Documents" {
		t.Fatalf("ambiguous folder label: %q", got)
	}
	if got := snapshotJobLabel("database", sources); got != "database" {
		t.Fatalf("database label: %q", got)
	}
	if got := snapshotJobLabel("fs-photos-87654321", ""); got != "photos" {
		t.Fatalf("removed folder restore point: %q", got)
	}
	if got := latestBackup("id\t2026-12-09T12:00:00Z\thost\tfs-photos-87654321\n", sources); !strings.HasPrefix(got, "Photos · ") {
		t.Fatalf("latest backup label: %q", got)
	}
}
