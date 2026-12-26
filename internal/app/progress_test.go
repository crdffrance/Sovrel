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

func TestReuseSummary(t *testing.T) {
	for _, tc := range []struct {
		reused, fresh int64
		want          string
	}{
		{0, 0, "reused 0 B (dedup --)"},
		{0, 1024, "reused 0 B (dedup 0%)"},
		{1024, 0, "reused 1.0 KiB (dedup 100%)"},
		{3 << 20, 1 << 20, "reused 3.0 MiB (dedup 75.0%)"},
		{1, 1 << 40, "reused 1 B (dedup <0.1%)"},
		{1 << 40, 1, "reused 1.0 TiB (dedup >99.9%)"},
	} {
		st := model.Stats{ReusedBytes: tc.reused, NewBytes: tc.fresh, ProcessedBytes: 1, UploadedBytes: 1}
		if got := reuseSummary(st); got != tc.want {
			t.Errorf("%d reused, %d new: got %q, want %q", tc.reused, tc.fresh, got, tc.want)
		}
	}
}

func TestLiveBackupLine(t *testing.T) {
	p := newBackupProgress(io.Discard, "home", 0, 0)
	st := model.Stats{ProcessedBytes: 8 << 30, ReusedBytes: 8 << 30, Files: 623300, CurrentPath: "/data/hidden.json.gz"}
	p.redact = func(s string) string { return strings.ReplaceAll(s, "hidden", "safe") }
	for _, width := range []int{64, 80, 120, 190} {
		got := p.liveLine(st, width, "Backing up", "8.0 GiB", "623300 files", "3166 files/s · processed 3.4 MiB/s · sent 0 B/s")
		if len(got) >= width || strings.Contains(got, "hidden") || !strings.Contains(got, "Backing up") || !strings.Contains(got, "reused 8.0 GiB (dedup 100%)") || !strings.Contains(got, "sent 0 B") {
			t.Errorf("width %d: %q", width, got)
		}
		if width >= 80 && !strings.Contains(got, "623300 files") || width >= 120 && !strings.Contains(got, "3166 files/s") || width >= 190 && !strings.Contains(got, "safe.json.gz") {
			t.Errorf("missing details at width %d: %q", width, got)
		}
	}
}

func TestBackupProgressBeforeSuccessfulCommit(t *testing.T) {
	for _, term := range []bool{false, true} {
		var buf bytes.Buffer
		p := newBackupProgress(&buf, "test", 1, 100)
		p.terminal = term
		st := model.Stats{ProcessedBytes: 100, ReusedBytes: 40, NewBytes: 60, PackWait: 3 * time.Second}
		p.update(st)
		p.finish(false, st)
		got := buf.String()
		if !strings.Contains(got, "processing pack 3s") || !strings.Contains(got, "reused 40 B (dedup 40.0%)") || !strings.Contains(got, "99%") || strings.Contains(got, "100%") {
			t.Fatal(got)
		}
	}
}

func TestDiscardedReadCountersInSummary(t *testing.T) {
	s := sourceReadSummary(model.Stats{SourceReadFiles: 1, ReadBytes: 12 << 20, DiscardedBytes: 4 << 20, WithheldBytes: 2 << 20})
	if !strings.Contains(s, "discarded 4.0 MiB") || !strings.Contains(s, "read 1 file (12.0 MiB)") {
		t.Fatal(s)
	}
}
