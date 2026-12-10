//go:build windows

package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestVSSVolumeAndDeviceValidation(t *testing.T) {
	volume, relative, err := vssVolume(`C:\Users\Me\Documents`)
	if err != nil || volume != "C:" || relative != `Users\Me\Documents` {
		t.Fatalf("unexpected VSS path mapping: %q %q %v", volume, relative, err)
	}
	if _, _, err := vssVolume(`\\server\share\folder`); err == nil {
		t.Fatal("UNC source was accepted as a local VSS volume")
	}
	if !shadowDevicePattern.MatchString(`\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy42`) ||
		shadowDevicePattern.MatchString(`\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy42\other`) {
		t.Fatal("invalid shadow device validation")
	}
}

func TestVSSSourceSnapshotIntegration(t *testing.T) {
	if os.Getenv("SOVREL_TEST_VSS") != "1" {
		t.Skip("set SOVREL_TEST_VSS=1 on an elevated disposable Windows machine")
	}
	source := t.TempDir()
	path := filepath.Join(source, "sample.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	createTestJunction(t, filepath.Join(source, "Ma musique"), t.TempDir())
	roots, consistency, cleanup, err := prepareSourceRoots(t.Context(), []model.Root{{Name: "sample", Path: source}}, "required", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Errorf("release VSS source: %v", err)
		}
	}()
	if consistency != "vss-per-volume" || roots[0].OriginalPath != source {
		t.Fatalf("unexpected source mapping: %q %+v", consistency, roots)
	}
	if err := os.WriteFile(path, []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}
	frozen, err := os.ReadFile(filepath.Join(roots[0].Path, "sample.txt"))
	if err != nil || string(frozen) != "before" {
		t.Fatalf("VSS source changed after live edit: %q, %v", frozen, err)
	}
	var preview bytes.Buffer
	if err := Preview(t.Context(), model.Options{}, model.Job{Roots: roots}, &preview); err != nil {
		t.Fatalf("preview source from VSS: %v", err)
	}
	if !strings.Contains(preview.String(), "exclude\tsample/Ma musique\t") {
		t.Fatalf("VSS preview did not exclude the junction:\n%s", preview.String())
	}
}
