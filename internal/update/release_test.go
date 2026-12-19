package update

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestCheckAuthenticatesStableReleaseAndPreventsRollback(t *testing.T) {
	checksums, err := os.ReadFile(filepath.Join("testdata", "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := os.ReadFile(filepath.Join("testdata", "SHA256SUMS.sig"))
	if err != nil {
		t.Fatal(err)
	}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var data []byte
		switch request.URL.Path {
		case "/latest":
			data = []byte(`{"tag_name":"v0.1.2","draft":false,"prerelease":false}`)
		case "/download/v0.1.2/SHA256SUMS":
			data = checksums
		case "/download/v0.1.2/SHA256SUMS.sig":
			data = signature
		case "/download/v0.1.2/sovrel-v0.1.2-linux-arm64.tar.gz":
			data = []byte("modified archive")
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), ContentLength: 0}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data))), ContentLength: int64(len(data))}, nil
	})
	client := &Client{HTTP: &http.Client{Transport: transport}, LatestURL: "https://example.test/latest", ReleaseURL: "https://example.test/download"}
	for _, current := range []string{"v0.1.1", "0.1.1-console.92606d333243", "v0.1.2-console.abcdef123456"} {
		candidate, err := client.Check(context.Background(), current, "arm64")
		if err != nil || candidate == nil || candidate.Tag != "v0.1.2" || candidate.SHA256 == "" {
			t.Fatalf("%s: unexpected candidate: %+v, %v", current, candidate, err)
		}
	}
	t.Run("modified archive is discarded", func(t *testing.T) {
		candidate, err := client.Check(t.Context(), "v0.1.1", "arm64")
		if err != nil || candidate == nil {
			t.Fatalf("missing update: %v", err)
		}
		dir := t.TempDir()
		if _, err = client.DownloadVerified(t.Context(), candidate, dir); err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("expected checksum failure, got %v", err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("unverified download left on disk: %v, %v", entries, err)
		}
	})
	for _, current := range []string{"v0.1.2", "v0.1.3", "0.1.3-console.92606d333243"} {
		candidate, err := client.Check(context.Background(), current, "arm64")
		if err != nil || candidate != nil {
			t.Fatalf("%s: expected no rollback, got %+v, %v", current, candidate, err)
		}
	}
	checksums = append([]byte(nil), checksums...)
	checksums[0] ^= 1
	for _, current := range []string{"v0.1.1", "0.1.2-console.92606d333243"} {
		if _, err := client.Check(context.Background(), current, "arm64"); err == nil {
			t.Fatalf("%s: accepted changed signed checksums", current)
		}
	}
}

func TestChecksumRejectsMissingAndDuplicateAsset(t *testing.T) {
	name := "sovrel-v0.1.2-linux-arm64.tar.gz"
	line := strings.Repeat("a", 64) + "  " + name + "\n"
	if _, err := checksumFor([]byte(line), name); err != nil {
		t.Fatal(err)
	}
	if _, err := checksumFor([]byte(line+line), name); err == nil {
		t.Fatal("accepted duplicate digest")
	}
	if _, err := checksumFor([]byte(line), "other.tar.gz"); err == nil {
		t.Fatal("accepted missing asset")
	}
}

func TestPreviewVersionCanMoveToSameStableVersion(t *testing.T) {
	preview, isPreview, err := parseInstalledVersion("v0.1.25-beta.1")
	stable, stableIsPreview, stableErr := parseInstalledVersion("v0.1.25")
	if err != nil || stableErr != nil || !isPreview || stableIsPreview || preview != stable {
		t.Fatalf("preview to stable comparison: %v %v %v %v", preview, stable, err, stableErr)
	}
	if _, _, err := parseInstalledVersion("v0.1.25-beta.0"); err == nil {
		t.Fatal("accepted invalid preview version")
	}
}

func TestReleaseChannelSelectsNewestEligibleVersion(t *testing.T) {
	installed, err := orderRelease("v0.1.25-beta.2")
	if err != nil {
		t.Fatal(err)
	}
	releases := []releaseMetadata{
		{Tag: "v0.1.27-beta.1", Prerelease: true, Draft: true},
		{Tag: "v0.1.26-beta.1", Prerelease: true},
		{Tag: "v0.1.25", Prerelease: false},
		{Tag: "v0.1.26-rc.2", Prerelease: true},
		{Tag: "v0.1.28-beta.1", Prerelease: false},
	}
	if got := chooseRelease(releases, installed, "stable"); got.Tag != "v0.1.25" {
		t.Fatalf("stable channel chose %q", got.Tag)
	}
	if got := chooseRelease(releases, installed, "preview"); got.Tag != "v0.1.26-rc.2" {
		t.Fatalf("preview channel chose %q", got.Tag)
	}
	stable, err := orderRelease("v0.1.26")
	if err != nil {
		t.Fatal(err)
	}
	if got := chooseRelease(releases, stable, "preview"); got.Tag != "" {
		t.Fatalf("preview channel offered rollback to %q", got.Tag)
	}
	for _, pair := range [][2]string{
		{"v0.1.26-beta.2", "v0.1.26-rc.1"},
		{"v0.1.26-rc.1", "v0.1.26"},
		{"v0.1.26", "v0.1.27-alpha.1"},
	} {
		old, oldErr := orderRelease(pair[0])
		newer, newErr := orderRelease(pair[1])
		if oldErr != nil || newErr != nil || !newer.newerThan(old) || old.newerThan(newer) {
			t.Fatalf("invalid update ordering %s -> %s: %v, %v", pair[0], pair[1], oldErr, newErr)
		}
	}
}

func TestPreviewChannelAuthenticatesSelectedRelease(t *testing.T) {
	checksums, err := os.ReadFile(filepath.Join("testdata", "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := os.ReadFile(filepath.Join("testdata", "SHA256SUMS.sig"))
	if err != nil {
		t.Fatal(err)
	}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var data []byte
		switch request.URL.Path {
		case "/releases":
			data = []byte(`[{"tag_name":"v0.1.2","draft":false,"prerelease":false}]`)
		case "/download/v0.1.2/SHA256SUMS":
			data = checksums
		case "/download/v0.1.2/SHA256SUMS.sig":
			data = signature
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), ContentLength: 0}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data))), ContentLength: int64(len(data))}, nil
	})
	client := &Client{HTTP: &http.Client{Transport: transport}, PreviewURL: "https://example.test/releases", ReleaseURL: "https://example.test/download"}
	candidate, err := client.CheckForPlatformChannel(context.Background(), "v0.1.1", "linux", "arm64", "preview")
	if err != nil || candidate == nil || candidate.Tag != "v0.1.2" || candidate.SHA256 == "" {
		t.Fatalf("preview candidate: %+v, %v", candidate, err)
	}
}

func TestConsolePilotIsInstalledOnly(t *testing.T) {
	const pilot = "0.4.0-console.92606d333243"
	for _, current := range []string{pilot, "v" + pilot, "0.4.0-console.abcdef123456"} {
		core, preview, err := parseInstalledVersion(current)
		if err != nil || !preview || core != (version{0, 4, 0}) {
			t.Fatalf("pilot %q: %v, %v, %v", current, core, preview, err)
		}
		if _, err := orderRelease(current); err == nil {
			t.Fatalf("accepted pilot as a public version: %s", current)
		}
		for tag, want := range map[string]bool{
			"v0.4.0": true, "v0.4.1": true, "v0.3.99": false, "v0.4.0-rc.12": false,
			"v0.4.1-console.abcdef123456": false,
		} {
			if NewerVersion(tag, current) != want {
				t.Errorf("unexpected order %s -> %s", current, tag)
			}
		}
	}
	installed, err := orderInstalled(pilot)
	if err != nil {
		t.Fatal(err)
	}
	releases := []releaseMetadata{
		{Tag: "v0.4.2-console.abcdef123456", Prerelease: true},
		{Tag: "v0.4.3-console.abcdef123456"},
		{Tag: "v0.4.2", Draft: true},
		{Tag: "v0.4.1-beta.1", Prerelease: true},
		{Tag: "v0.4.0"},
	}
	for channel, want := range map[string]string{"stable": "v0.4.0", "preview": "v0.4.1-beta.1"} {
		if got := chooseRelease(releases, installed, channel); got.Tag != want {
			t.Errorf("%s channel chose %q", channel, got.Tag)
		}
	}
	for _, bad := range []string{
		"0.4.0-console.dev", pilot + "0", pilot + "\n", pilot[:len(pilot)-1],
		"0.4.0-console.abcde123456g", "00.4.0-console.abcdef123456",
		"0.4.0-rc.1-console.abcdef123456", "main-92606d333243",
		"18446744073709551616.0.0-console.abcdef123456",
	} {
		if _, err := orderInstalled(bad); err == nil {
			t.Errorf("accepted invalid pilot %q", bad)
		}
	}
}
