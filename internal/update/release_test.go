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
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), ContentLength: 0}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data))), ContentLength: int64(len(data))}, nil
	})
	client := &Client{HTTP: &http.Client{Transport: transport}, LatestURL: "https://example.test/latest", ReleaseURL: "https://example.test/download"}
	candidate, err := client.Check(context.Background(), "v0.1.1", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if candidate == nil || candidate.Tag != "v0.1.2" || candidate.SHA256 == "" {
		t.Fatalf("unexpected candidate: %+v", candidate)
	}
	for _, current := range []string{"v0.1.2", "v0.1.3"} {
		candidate, err := client.Check(context.Background(), current, "arm64")
		if err != nil || candidate != nil {
			t.Fatalf("%s: expected no rollback, got %+v, %v", current, candidate, err)
		}
	}
	checksums = append([]byte(nil), checksums...)
	checksums[0] ^= 1
	if _, err := client.Check(context.Background(), "v0.1.1", "arm64"); err == nil {
		t.Fatal("accepted changed signed checksums")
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
