package app

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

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

func TestBackupRatesSeparateReuseAndTransfers(t *testing.T) {
	p := newBackupProgress(io.Discard, "files", 0, 0)
	at := p.start.Add(2 * time.Second)
	if got := p.rates(at, model.Stats{Files: 10, ProcessedBytes: 8 << 20, UploadedBytes: 1 << 20}); got != "5 files/s · processed 4.0 MiB/s · sent 512.0 KiB/s" {
		t.Fatal(got)
	}
	if got := p.rates(at.Add(time.Second), model.Stats{Files: 16, ProcessedBytes: 9 << 20, UploadedBytes: 1 << 20}); got != "6 files/s · processed 1.0 MiB/s · sent 0 B/s" {
		t.Fatal(got)
	}
	if got := p.rates(at.Add(2*time.Second), model.Stats{Files: 16, ProcessedBytes: 8 << 20, UploadedBytes: 2 << 20}); got != "0 files/s · processed 0 B/s · sent 1.0 MiB/s" {
		t.Fatal(got)
	}
}
