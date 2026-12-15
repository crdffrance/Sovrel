package update

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMacInstallerUsesSignedReleaseManifest(t *testing.T) {
	checksums, err := os.ReadFile(filepath.Join("testdata", "mac-installer-SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := os.ReadFile(filepath.Join("testdata", "mac-installer-SHA256SUMS.sig"))
	if err != nil {
		t.Fatal(err)
	}
	const name = "sovrel-v0.1.55-setup-macos-universal.pkg"
	archiveHash, err := checksumFor(checksums, "sovrel-v0.1.55-desktop-macos-arm64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	candidate := &Candidate{Tag: "v0.1.55", Archive: "sovrel-v0.1.55-desktop-macos-arm64.tar.gz", SHA256: archiveHash,
		releaseURL: "https://example.test/download", checksums: checksums, signature: signature}
	requested := ""
	client := &Client{HTTP: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requested = request.URL.String()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("tampered package")), ContentLength: 16}, nil
	})}}
	dir := t.TempDir()
	if _, err := client.DownloadVerifiedMacInstaller(context.Background(), candidate, dir); err == nil || !strings.Contains(err.Error(), "signed SHA-256") {
		t.Fatalf("a tampered installer was accepted: %v", err)
	}
	if requested != "https://example.test/download/v0.1.55/"+name {
		t.Fatalf("downloaded unexpected release asset: %s", requested)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
		t.Fatalf("tampered installer was retained: %v", err)
	}
	candidate.signature = []byte("unverified")
	requested = ""
	if _, err := client.DownloadVerifiedMacInstaller(context.Background(), candidate, dir); err == nil || requested != "" {
		t.Fatalf("an unsigned installer reached the network: %v, %q", err, requested)
	}
}

func TestLiveMacInstallerDownload(t *testing.T) {
	if os.Getenv("SOVREL_TEST_LIVE_MAC_INSTALLER") != "1" {
		t.Skip("set SOVREL_TEST_LIVE_MAC_INSTALLER=1 to download the current signed macOS package")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	client := NewClient()
	candidate, err := client.CheckForPlatformChannel(ctx, "v0.1.54", "darwin", runtime.GOARCH, "stable")
	if err != nil || candidate == nil {
		t.Fatalf("check current release: %+v, %v", candidate, err)
	}
	dir := t.TempDir()
	if output := os.Getenv("SOVREL_TEST_MAC_INSTALLER_DIR"); output != "" {
		dir = output
	}
	path, err := client.DownloadVerifiedMacInstaller(ctx, candidate, dir)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() < 1<<20 {
		t.Fatalf("downloaded package is missing or too small: %v, %v", info, err)
	}
}
