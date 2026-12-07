package app

import (
	"bytes"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestProgressUsesProcessedBytesDuringLargeFile(t *testing.T) {
	var output bytes.Buffer
	p := newBackupProgress(&output, "documents", 2, 1024)
	p.update(model.Stats{Files: 0, ProcessedBytes: 512, UploadedBytes: 256, CurrentPath: "large.sql.gz"})
	if !strings.Contains(output.String(), "50%") || !strings.Contains(output.String(), "0/2 files") {
		t.Fatalf("progress did not advance inside the file: %q", output.String())
	}
}

func TestTerminalProgressEndsAtOneHundredPercent(t *testing.T) {
	var output bytes.Buffer
	p := newBackupProgress(&output, "documents", 2, 1024)
	p.terminal = true
	p.update(model.Stats{Files: 1, ProcessedBytes: 512, UploadedBytes: 256, CurrentPath: "large.sql.gz"})
	p.finish(true, model.Stats{Files: 2, ProcessedBytes: 1024, UploadedBytes: 512})
	if !strings.Contains(output.String(), "50%") || !strings.Contains(output.String(), "100%") || !strings.Contains(output.String(), "large.sql.gz") {
		t.Fatalf("terminal progress: %q", output.String())
	}
}
