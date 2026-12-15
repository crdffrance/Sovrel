package maint

import (
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/filemeta"
	"sovrel.local/sovrel/internal/model"
	"strings"
	"testing"
)

func TestNativeVSSRoundTrip(t *testing.T) {
	if os.Getenv("SOVREL_TEST_VSS") != "1" {
		t.Skip("requires elevated local Windows test volume")
	}
	r := setup(t)
	dir := t.TempDir()
	name := filepath.Join(dir, "verrouillé.txt")
	if err := os.WriteFile(name, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	expected, err := filemeta.Read(f)
	if err != nil {
		t.Fatal(err)
	}
	if err = filelock.Lock(f); err != nil {
		t.Fatal(err)
	}
	defer filelock.Unlock(f)
	ctx := t.Context()
	snap, _, err := engine.Backup(ctx, r.s, r.v, model.Options{Host: "pc", CacheDir: t.TempDir(), SourceSnapshots: "vss-required", ExtendedMetadata: true, StreamManifest: true, Warning: func(s string) { t.Log(s) }}, model.Job{Name: "docs", Roots: []model.Root{{Name: "root", Path: dir}}})
	if err != nil || snap.SourceConsistency != "vss" || snap.OmittedEntries() != 0 {
		t.Fatal("VSS", err, snap.OmittedEntries())
	}
	dest := t.TempDir()
	if err := RestoreWithProgress(WithExtendedMetadata(ctx), r.s, r.v, snap.ID, "", dest, "", func(p RestoreProgress) { t.Logf("%+v", p) }); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dest, "root", filepath.Base(name))
	b, err := os.ReadFile(out)
	if err != nil || string(b) != "original" {
		t.Fatal("restored file", err)
	}
	restored, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if a, err := filemeta.Read(restored); err != nil || len(a["windows.dacl"]) == 0 {
		t.Fatal("DACL", err)
	} else {
		// Restored ACLs are protected against inheritance from the destination.
		aces := func(data []byte) string { _, s, _ := strings.Cut(string(data), "("); return s }
		// The inherited flag becomes explicit when the restored DACL is protected.
		want := strings.ReplaceAll(aces(expected["windows.dacl"]), ";ID;", ";;")
		if !strings.HasPrefix(string(a["windows.dacl"]), "D:P") || want == "" || aces(a["windows.dacl"]) != want {
			t.Fatalf("restored access entries differ %s %s", a["windows.dacl"], expected["windows.dacl"])
		}
	}
	if err := RestoreDrill(ctx, r.s, r.v, t.TempDir(), "pc", []model.Job{{Name: "docs"}}, 2, nil, nil); err != nil {
		t.Fatal(err)
	}
}
