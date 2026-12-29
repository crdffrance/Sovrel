package update

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	repositoryURL = "https://github.com/crdffrance/Sovrel"
	latestURL     = "https://api.github.com/repos/crdffrance/Sovrel/releases/latest"
	previewURL    = "https://api.github.com/repos/crdffrance/Sovrel/releases?per_page=30"
	maxMetadata   = 1 << 20
	maxArchive    = 512 << 20
)

var stableVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var previewVersion = regexp.MustCompile(`^(v?[0-9]+\.[0-9]+\.[0-9]+)-(alpha|beta|rc)\.([1-9][0-9]*)$`)

// Console pilots identify the installed build by a 12-digit Git prefix.
// This syntax is never accepted for remote tags or asset names.
var installedConsolePilot = regexp.MustCompile(`^(v?[0-9]+\.[0-9]+\.[0-9]+)-console\.[a-f0-9]{12}$`)

type version [3]uint64

func parseVersion(value string) (version, error) {
	parts := stableVersion.FindStringSubmatch(value)
	if parts == nil {
		return version{}, fmt.Errorf("unsupported version %q", value)
	}
	var result version
	for i := range result {
		part, err := strconv.ParseUint(parts[i+1], 10, 64)
		if err != nil {
			return version{}, err
		}
		result[i] = part
	}
	return result, nil
}

func parseInstalledVersion(value string) (version, bool, error) {
	order, err := orderInstalled(value)
	return order.core, err == nil && order.stage != stageStable, err
}

func (v version) newerThan(other version) bool {
	for i := range v {
		if v[i] != other[i] {
			return v[i] > other[i]
		}
	}
	return false
}

type Client struct {
	paired        bool
	wait          func(context.Context, time.Duration) error
	beforeInstall func() error
	HTTP          *http.Client
	LatestURL     string
	PreviewURL    string
	ReleaseURL    string
}

// A cold TLS handshake on macOS can outlast the standard 10-second
// timeout. Share a separate pool for release requests only. Keep the system
// trust store, proxy, protocol negotiation and caller cancellation intact.
var releaseTransport = func() http.RoundTripper {
	if runtime.GOOS != "darwin" {
		return nil // http.Client uses the default transport.
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil
	}
	tr := base.Clone()
	tr.TLSHandshakeTimeout = 25 * time.Second
	return tr
}()

func NewClient() *Client {
	return &Client{
		HTTP: &http.Client{
			Transport: releaseTransport,
			Timeout:   5 * time.Minute,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 5 || req.URL.Scheme != "https" {
					return errors.New("insecure update redirect")
				}
				return nil
			},
		},
		LatestURL: latestURL, PreviewURL: previewURL, ReleaseURL: repositoryURL + "/releases/download",
	}
}

func (c *Client) fetch(ctx context.Context, address string, limit int64) ([]byte, error) {
	var data []byte
	err := c.get(ctx, address, "application/vnd.github+json", limit, func(r *http.Response) error {
		var err error
		data, err = io.ReadAll(io.LimitReader(r.Body, limit+1))
		if int64(len(data)) > limit {
			return errors.New("update metadata exceeds its size limit")
		}
		if err != nil {
			return &readFailure{err}
		}
		if r.ContentLength > 0 && int64(len(data)) != r.ContentLength {
			return &readFailure{io.ErrUnexpectedEOF}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func networkError(err error) error {
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) {
		return fmt.Errorf("HTTPS trust certificates are missing; install ca-certificates: %w", err)
	}
	return err
}

type Candidate struct {
	Tag        string
	Arch       string
	Archive    string
	SHA256     string
	releaseURL string
	checksums  []byte
	signature  []byte
}

func (candidate *Candidate) assetURL(name string) string {
	return candidate.releaseURL + "/" + url.PathEscape(candidate.Tag) + "/" + url.PathEscape(name)
}

func checksumFor(checksums []byte, name string) (string, error) {
	var value string
	for _, line := range strings.Split(string(checksums), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != name {
			continue
		}
		if value != "" {
			return "", errors.New("duplicate archive checksum")
		}
		if len(fields[0]) != sha256.Size*2 {
			return "", errors.New("invalid archive checksum")
		}
		if _, err := hex.DecodeString(fields[0]); err != nil || strings.ToLower(fields[0]) != fields[0] {
			return "", errors.New("invalid archive checksum")
		}
		value = fields[0]
	}
	if value == "" {
		return "", errors.New("archive is absent from signed checksums")
	}
	return value, nil
}

// Check discovers a newer stable release and authenticates its asset digest.
// It performs no filesystem changes.
func (c *Client) Check(ctx context.Context, current, arch string) (*Candidate, error) {
	return c.CheckForPlatform(ctx, current, "linux", arch)
}

func desktopArchive(tag, platform, arch string) (string, error) {
	if arch != "amd64" && arch != "arm64" {
		return "", errors.New("unsupported processor")
	}
	switch platform {
	case "linux":
		return "sovrel-" + tag + "-linux-" + arch + ".tar.gz", nil
	case "windows":
		return "sovrel-" + tag + "-desktop-windows-" + arch + ".zip", nil
	case "darwin":
		return "sovrel-" + tag + "-desktop-macos-" + arch + ".tar.gz", nil
	default:
		return "", errors.New("unsupported operating system")
	}
}

// CheckForPlatform authenticates a newer stable release for one operating system.
func (c *Client) CheckForPlatform(ctx context.Context, current, platform, arch string) (*Candidate, error) {
	return c.CheckForPlatformChannel(ctx, current, platform, arch, "stable")
}

type releaseMetadata struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

const (
	stageAlpha = iota
	stageBeta
	stageRC
	stagePilot
	stageStable
)

type releaseOrder struct {
	core   version
	stage  int
	number uint64
}

// For the same core version, only a stable release supersedes a pilot.
// Keep all comparisons against downloaded metadata on the strict public parser.
func orderInstalled(value string) (releaseOrder, error) {
	if m := installedConsolePilot.FindStringSubmatch(value); m != nil {
		core, err := parseVersion(m[1])
		return releaseOrder{core: core, stage: stagePilot}, err
	}
	return orderRelease(value)
}

func orderRelease(tag string) (releaseOrder, error) {
	if stableVersion.MatchString(tag) {
		core, err := parseVersion(tag)
		return releaseOrder{core: core, stage: stageStable}, err
	}
	match := previewVersion.FindStringSubmatch(tag)
	if match == nil {
		return releaseOrder{}, fmt.Errorf("unsupported version %q", tag)
	}
	core, err := parseVersion(match[1])
	if err != nil {
		return releaseOrder{}, err
	}
	number, err := strconv.ParseUint(match[3], 10, 64)
	if err != nil {
		return releaseOrder{}, err
	}
	stage := map[string]int{"alpha": stageAlpha, "beta": stageBeta, "rc": stageRC}[match[2]]
	return releaseOrder{core: core, stage: stage, number: number}, nil
}

func (v releaseOrder) newerThan(other releaseOrder) bool {
	if v.core != other.core {
		return v.core.newerThan(other.core)
	}
	if v.stage != other.stage {
		return v.stage > other.stage
	}
	return v.number > other.number
}

func chooseRelease(releases []releaseMetadata, installed releaseOrder, channel string) releaseMetadata {
	var selected releaseMetadata
	var newest releaseOrder
	for _, release := range releases {
		if release.Draft || !strings.HasPrefix(release.Tag, "v") {
			continue
		}
		order, err := orderRelease(release.Tag)
		if err != nil || release.Prerelease != (order.stage != stageStable) || channel == "stable" && order.stage != stageStable {
			continue
		}
		if order.newerThan(installed) && (selected.Tag == "" || order.newerThan(newest)) {
			selected, newest = release, order
		}
	}
	return selected
}

// CheckForPlatformChannel authenticates a newer stable or preview release.
// A preview channel can advance to stable, but a stable channel never offers a preview.
func (c *Client) CheckForPlatformChannel(ctx context.Context, current, platform, arch, channel string) (*Candidate, error) {
	if arch != "amd64" && arch != "arm64" {
		return nil, errors.New("unsupported processor")
	}
	if channel != "stable" && channel != "preview" {
		return nil, errors.New("update channel must be stable or preview")
	}
	installed, err := orderInstalled(current)
	if err != nil {
		return nil, err
	}
	address := c.LatestURL
	if channel == "preview" {
		address = c.PreviewURL
	}
	data, err := c.fetch(ctx, address, maxMetadata)
	if err != nil {
		return nil, err
	}
	var releases []releaseMetadata
	if channel == "stable" {
		var release releaseMetadata
		if err := json.Unmarshal(data, &release); err != nil {
			return nil, err
		}
		order, err := orderRelease(release.Tag)
		if err != nil || !strings.HasPrefix(release.Tag, "v") || release.Draft || release.Prerelease || order.stage != stageStable {
			return nil, errors.New("latest GitHub release is not a stable version")
		}
		releases = []releaseMetadata{release}
	} else if err := json.Unmarshal(data, &releases); err != nil {
		return nil, err
	}
	selected := chooseRelease(releases, installed, channel)
	if selected.Tag == "" {
		return nil, nil
	}
	archive, err := desktopArchive(selected.Tag, platform, arch)
	if err != nil {
		return nil, err
	}
	candidate := &Candidate{
		Tag: selected.Tag, Arch: arch,
		Archive:    archive,
		releaseURL: c.ReleaseURL,
	}
	checksums, err := c.fetch(ctx, candidate.assetURL("SHA256SUMS"), maxMetadata)
	if err != nil {
		return nil, err
	}
	signature, err := c.fetch(ctx, candidate.assetURL("SHA256SUMS.sig"), 8192)
	if err != nil {
		return nil, err
	}
	if err := VerifySignature(checksums, signature); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrVerification, err)
	}
	candidate.checksums = checksums
	candidate.signature = signature
	candidate.SHA256, err = checksumFor(checksums, candidate.Archive)
	return candidate, err
}
