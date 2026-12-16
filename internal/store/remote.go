package store

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/privatefile"
)

// RemoteConfig is deliberately limited to an append-only second copy.
// The remote provider need not offer a conditional replacement operation.
type RemoteConfig struct {
	Provider   string `yaml:"provider"`
	ConfigFile string `yaml:"config_file"`
	CAFile     string `yaml:"ca_file,omitempty"`
}

var remoteSegment = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]*$")

func remotePath(p string) bool {
	if !validKey(p) || len(p) > 1024 {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if !remoteSegment.MatchString(seg) || strings.HasSuffix(seg, ".") {
			return false
		}
	}
	return true
}

func ValidateRemote(c Config) error {
	r := c.Remote
	if r == nil || !filepath.IsAbs(r.ConfigFile) || !remotePath(c.Prefix) || c.LocalPath != "" || c.SMB != nil || c.Bucket != "" || c.AccessKeyID != "" || c.SecretAccessKey != "" || c.SessionToken != "" || c.Endpoint != "" || c.ObjectLockMode != "" || c.ObjectLockDays != 0 {
		return errors.New("choose only a remote provider, an absolute private config file and a dedicated prefix")
	}
	if r.CAFile != "" && (r.Provider != "webdav" || !filepath.IsAbs(r.CAFile)) {
		return errors.New("ca_file requires WebDAV and an absolute certificate path")
	}
	switch r.Provider {
	case "sftp", "webdav", "drive", "onedrive":
	case "b2":
		if !strings.Contains(c.Prefix, "/") {
			return errors.New("use bucket/folder as the B2 prefix")
		}
	default:
		return errors.New("use sftp, webdav, drive, onedrive or b2")
	}
	return nil
}

// Only accept one dedicated profile. In particular never permit remote shell
// commands, password commands, custom endpoints for token exchange or aliases.
func validateProfile(provider string, rd io.Reader) error {
	allowed := map[string]string{
		"sftp":     "host port user pass key_file key_file_pass known_hosts_file shell_type disable_hashcheck",
		"webdav":   "url vendor user pass",
		"drive":    "scope token client_id client_secret root_folder_id team_drive",
		"onedrive": "token client_id client_secret drive_id drive_type",
		"b2":       "account key",
	}
	if _, ok := allowed[provider]; !ok {
		return errors.New("unknown remote provider")
	}
	seen := map[string]string{}
	scan := bufio.NewScanner(rd)
	section := false
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if !section && line == "[sovrel]" {
			section = true
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		_, exists := seen[k]
		if !ok || !section || exists || !remoteSegment.MatchString(k) || k != "type" && !strings.Contains(" "+allowed[provider]+" ", " "+k+" ") || strings.ContainsAny(v, "\x00\r\n") {
			return errors.New("use a dedicated [sovrel] profile with only supported provider options")
		}
		seen[k] = v
	}
	if scan.Err() != nil || seen["type"] != provider {
		return errors.New("the private [sovrel] profile must match the selected provider")
	}
	switch provider {
	case "sftp":
		if seen["host"] == "" || seen["user"] == "" || !filepath.IsAbs(seen["known_hosts_file"]) || seen["pass"] == "" && !filepath.IsAbs(seen["key_file"]) || seen["shell_type"] != "" && seen["shell_type"] != "none" {
			return errors.New("SFTP needs host, user, a password or absolute private key, and an absolute known_hosts_file")
		}
	case "webdav":
		u, err := url.Parse(seen["url"])
		if err != nil || u.Hostname() == "" || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("WebDAV requires HTTPS without embedded credentials")
		}
	case "drive", "onedrive":
		if seen["token"] == "" {
			return errors.New("authorize the dedicated cloud profile first")
		}
	case "b2":
		if seen["account"] == "" || seen["key"] == "" {
			return errors.New("provide a dedicated B2 account and application key")
		}
	}
	return nil
}

type remoteCopy struct {
	config       RemoteConfig
	prefix, tool string
	// Serialize OAuth refreshes for providers which rotate tokens.
	auth sync.Mutex
}

func openRemote(c Config) (*remoteCopy, error) {
	if err := ValidateRemote(c); err != nil {
		return nil, err
	}
	name := c.Remote.ConfigFile
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(name)); err != nil {
		return nil, err
	}
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 256<<10 {
		return nil, errors.New("choose a private remote configuration file")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(info, st) || privatefile.CheckOpen(f, st) != nil || !trustedProfile(st) {
		return nil, errors.New("untrusted remote profile ownership or permissions")
	}
	if err = validateProfile(c.Remote.Provider, io.LimitReader(f, 256<<10)); err != nil {
		return nil, err
	}
	tool, err := remoteTool()
	if err != nil {
		return nil, err
	}
	return &remoteCopy{config: *c.Remote, prefix: "sovrel:" + c.Prefix, tool: tool}, nil
}

type remoteOutput struct {
	buffer bytes.Buffer
	limit  int64
}

func (o *remoteOutput) Write(b []byte) (int, error) {
	if int64(o.buffer.Len()+len(b)) > o.limit {
		return 0, errors.New("remote result too large")
	}
	return o.buffer.Write(b)
}

func (r *remoteCopy) run(ctx context.Context, limit int64, args ...string) ([]byte, error) {
	if r.config.Provider == "drive" || r.config.Provider == "onedrive" {
		r.auth.Lock()
		defer r.auth.Unlock()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args = append(args, "--config", r.config.ConfigFile, "--ask-password=false", "--retries", "2", "--low-level-retries", "2", "--contimeout", "15s", "--timeout", "90s", "--log-level", "ERROR")
	if r.config.Provider == "sftp" {
		args = append(args, "--sftp-shell-type", "none", "--sftp-disable-hashcheck")
	}
	if r.config.CAFile != "" {
		args = append(args, "--ca-cert", r.config.CAFile)
	}
	cmd := exec.CommandContext(ctx, r.tool, args...)
	cmd.Dir = filepath.Dir(r.tool)
	cmd.WaitDelay = 5 * time.Second
	// No ambient RCLONE_*, proxy, credential overrides or inherited command hooks.
	cmd.Env = []string{"LC_ALL=C"}
	remoteProcess(cmd)
	out := remoteOutput{limit: limit}
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			switch exit.ExitCode() {
			case 3, 4:
				return nil, ErrNotFound
			}
			return nil, fmt.Errorf("%s %s failed (rclone exit %d). Check the connection, profile and permissions", r.config.Provider, args[0], exit.ExitCode())
		}
		return nil, fmt.Errorf("remote %s failed: %w", args[0], err)
	}
	return out.buffer.Bytes(), nil
}
func (r *remoteCopy) Get(ctx context.Context, key string) ([]byte, error) {
	if !remotePath(key) {
		return nil, errors.New("invalid remote object name")
	}
	max := maxObjectSizeForKey(key)
	b, err := r.run(ctx, max, "cat", r.prefix+"/"+key, "--count", strconv.FormatInt(max+1, 10), "--max-depth", "1")
	if err == nil && len(b) == 0 {
		return nil, errors.New("empty remote object")
	}
	return b, err
}

func (r *remoteCopy) PutNew(ctx context.Context, key string, data []byte) error {
	if !remotePath(key) || !replicatedKey(key) && key != replicaReadyKey || len(data) == 0 || int64(len(data)) > maxObjectSizeForKey(key) {
		return errors.New("invalid second copy object")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp("", "sovrel-copy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = privatefile.RestrictOpen(f, 0600); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	// copyExact reads the object back even if rclone skipped a pre-existing
	// name. A differing payload must fail before publication of the primary.
	_, err = r.run(ctx, 0, "copyto", f.Name(), r.prefix+"/"+key, "--immutable", "--ignore-existing", "--no-traverse", "--no-update-modtime")
	return err
}
func (r *remoteCopy) List(ctx context.Context, prefix string) ([]string, error) {
	dir := strings.TrimSuffix(prefix, "/")
	if dir != "" && !remotePath(dir) {
		return nil, errors.New("invalid remote prefix")
	}
	if !strings.HasSuffix(prefix, "/") {
		dir = ""
	}
	target := r.prefix
	if dir != "" {
		target += "/" + dir
		dir += "/"
	}
	data, err := r.run(ctx, 64<<20, "lsf", target, "--recursive", "--files-only", "--format", "p")
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for item := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		if item == "" {
			continue
		}
		name := dir + item
		if !remotePath(name) {
			return nil, errors.New("invalid remote listing")
		}
		if strings.HasPrefix(name, prefix) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	for i := 1; i < len(out); i++ {
		if out[i] == out[i-1] {
			return nil, errors.New("duplicate object in remote listing")
		}
	}
	return out, nil
}
func (r *remoteCopy) Delete(context.Context, string) error { return os.ErrPermission }
