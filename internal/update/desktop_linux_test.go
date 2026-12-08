//go:build linux

package update

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractLinuxDesktopPair(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "sovrel-v0.1.25-linux-amd64.tar.gz")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	writer := tar.NewWriter(gz)
	packageName := "sovrel-v0.1.25-linux-amd64"
	for _, item := range []struct{ name, body string }{{"sovrel", "#!/bin/sh\necho 'sovrel v0.1.25'\n"}, {"sovrel-gui", "#!/bin/sh\necho 'v0.1.25'\n"}} {
		data := []byte(item.body)
		if err := writer.WriteHeader(&tar.Header{Name: packageName + "/" + item.name, Mode: 0755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	targets := DesktopTargets{CLI: filepath.Join(dir, "target-sovrel"), GUI: filepath.Join(dir, "target-sovrel-gui")}
	staged, err := extractDesktop(archive, targets)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(staged.CLI)
	defer os.Remove(staged.GUI)
	if err := checkDesktopPair(t.Context(), staged, "v0.1.25"); err != nil {
		t.Fatal(err)
	}
}
