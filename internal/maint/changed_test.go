package maint

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
)

// Trigger an actual append after chunking starts. An accepted file must
// have one version's exact bytes, even after verification and a cold restore.
func TestChangedFileRoundTrip(t *testing.T) {
	r := setup(t)
	src := t.TempDir()
	const file = "a-data.bin"
	original := bytes.Repeat([]byte("original data\n"), 420000)
	suffix := bytes.Repeat([]byte("appended\n"), 100000)
	filePath := filepath.Join(src, file)
	if err := os.WriteFile(filePath, original, 0600); err != nil {
		t.Fatal(err)
	}
	job := model.Job{Name: "changes", Roots: []model.Root{{Name: "www", Path: src}}}
	opt := model.Options{Host: "host", CacheDir: t.TempDir(), Workers: 3, StreamManifest: true, Compression: "auto"}
	ctx := t.Context()
	old, _, err := engine.Backup(ctx, r.s, r.v, opt, job)
	if err != nil {
		t.Fatal(err)
	}
	opt.CacheDir = t.TempDir()
	changed := false
	opt.PaceSource = func(ctx context.Context, n int) error {
		if changed {
			return nil
		}
		changed = true
		f, err := os.OpenFile(filePath, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		if _, err = f.Write(suffix); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}
	var logs []string
	opt.Info = func(msg string) { logs = append(logs, msg) }
	next, stats, err := engine.Backup(ctx, r.s, r.v, opt, job)
	if err != nil {
		t.Fatal(err)
	}
	final := append(original[:len(original):len(original)], suffix...)
	if !changed || next.OmittedEntries() != 0 || stats.Files != 1 || stats.ProcessedBytes != int64(len(final)) || !strings.Contains(strings.Join(logs, " "), "Recovered 1 of 1") {
		t.Fatalf("unstable file was not recovered exactly once: %+v %v", stats, logs)
	}
	if err := Verify(ctx, r.s, r.v, t.TempDir(), 30, true, 3); err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		id   string
		want []byte
	}{{old.ID, original}, {next.ID, final}} {
		dest := filepath.Join(t.TempDir(), "restored")
		if err := Restore(ctx, r.s, r.v, sample.id, "", dest, 3); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dest, "www", file))
		if err != nil || !bytes.Equal(got, sample.want) {
			t.Fatalf("restored %d bytes, wanted %d: %v", len(got), len(sample.want), err)
		}
	}
}
