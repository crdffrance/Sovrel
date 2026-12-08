package main

import (
	"strings"
	"testing"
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
