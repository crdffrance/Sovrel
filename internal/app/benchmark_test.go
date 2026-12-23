package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/store"
)

func TestLocalBenchmark(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(k, dir)
	}
	var buf bytes.Buffer
	cfg := filepath.Join(dir, "no-config")
	run := func(ctx context.Context, args ...string) error {
		buf.Reset()
		return benchmark(ctx, cfg, args, &buf, io.Discard)
	}
	for _, args := range [][]string{{"--workers", "0"}, {"--files", "201"}, {"--files", "-100"}, {"--repository"}, {"--files", "100100"}} {
		if run(t.Context(), args...) == nil {
			t.Fatal(args)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(run(ctx), context.Canceled) {
		t.Fatal("cancel")
	}
	if err := run(t.Context(), "--files", "100", "--json"); err != nil {
		t.Fatal(err)
	}
	var r perfReport
	if err := json.Unmarshal(buf.Bytes(), &r); err != nil || len(r.Runs) != 5 || len(r.RemoteMS) != 0 || len(r.SyncMS) != 5 || r.Runs[0].Stages["seal"] <= 0 || r.Runs[0].Dominant == "" || r.Runs[1].Sent != 0 || r.Runs[2].Read < 2048 || bytes.Contains(buf.Bytes(), []byte(dir)) {
		t.Fatal(err, buf.String())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Fatal(err, entries)
	}
}

func TestBenchmarkHeaderReadOnly(t *testing.T) {
	dir := t.TempDir()
	cfg := store.Config{LocalPath: filepath.Join(dir, "repo-target")}
	var report perfReport
	if err := report.repository(t.Context(), cfg); err == nil {
		t.Fatal("missing repo")
	}
	if _, err := os.Stat(cfg.LocalPath); !os.IsNotExist(err) {
		t.Fatal("probe created a directory")
	}
	header := filepath.Join(cfg.LocalPath, "repo", "recovery-v1")
	if err := os.MkdirAll(filepath.Dir(header), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(header, []byte("fixture-header"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := report.repository(t.Context(), cfg); err != nil || len(report.RemoteMS) != 3 {
		t.Fatal(err, report.RemoteMS)
	}
	if b, err := os.ReadFile(header); err != nil || string(b) != "fixture-header" {
		t.Fatal(err)
	}
	if list, err := os.ReadDir(cfg.LocalPath); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
}
