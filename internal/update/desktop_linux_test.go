//go:build linux

package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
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

func TestLinuxTerminalPairWaitsForRollbackAndReportsErrors(t *testing.T) {
	dir := t.TempDir()
	targets := DesktopTargets{CLI: filepath.Join(dir, "sovrel"), GUI: filepath.Join(dir, "sovrel-gui")}
	desktopTestExecutable(t, targets.CLI, "v0.1.50", false)
	desktopTestExecutable(t, targets.GUI, "v0.1.50", true)
	desktopTestExecutable(t, targets.CLI+".previous", "v0.1.49", false)
	desktopTestExecutable(t, targets.GUI+".previous", "v0.1.49", true)
	if err := writeRollbackSeal(targets, DesktopTargets{CLI: targets.CLI + ".previous", GUI: targets.GUI + ".previous"}); err != nil {
		t.Fatal(err)
	}
	client := NewClient()
	var log bytes.Buffer
	version, err := client.runTerminalPair(t.Context(), targets, nil, true, &log)
	if err != nil || version != "v0.1.49" {
		t.Fatalf("rollback: %q, %v", version, err)
	}
	if err := checkDesktopPair(t.Context(), targets, version); err != nil {
		t.Fatal(err)
	}
	status, err := ReadDesktopUpdateStatus(targets.CLI)
	if err != nil || status.State != "complete" || status.Version != version {
		t.Fatalf("status: %+v %v", status, err)
	}
	if _, err := client.runTerminalPair(t.Context(), targets, &Candidate{Tag: "v0.1.51"}, false, &log); err == nil {
		t.Fatal("invalid update accepted")
	}
	status, err = ReadDesktopUpdateStatus(targets.CLI)
	if err != nil || status.State != "failed" {
		t.Fatalf("status: %+v %v", status, err)
	}
	if err := checkDesktopPair(t.Context(), targets, version); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "Close the desktop") {
		t.Fatal(log.String())
	}
}
