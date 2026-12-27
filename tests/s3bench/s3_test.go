// Package s3bench compares CLI binaries against a disposable loopback S3 server.
package s3bench

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	prng "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A single budget per direction, shared by all requests. Only HTTP body
// bytes count, not the headers or the latency added by the proxy.
type linkBudget struct {
	mu             sync.Mutex
	next           time.Time
	bytesPerSecond int64
	// Diagnostic counters only. Concurrent waits can overlap in wall time.
	payload, calls, late atomic.Int64
}

type limitedBody struct {
	io.ReadCloser
	ctx    context.Context
	budget *linkBudget
}

func (b limitedBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf[:min(len(buf), 32<<10)])
	if n == 0 {
		return n, err
	}
	l := b.budget
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	end := l.next.Add(time.Duration(int64(n) * int64(time.Second) / l.bytesPerSecond))
	l.next = end
	l.mu.Unlock()
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	case <-time.After(time.Until(end)):
		l.late.Add(int64(max(time.Since(end), 0)))
		l.payload.Add(int64(n))
		l.calls.Add(1)
		return n, err
	}
}

func TestS3Bench(t *testing.T) {
	cli := os.Getenv("SOVREL_BENCH_CLI")
	if cli == "" {
		t.Skip("opt in with SOVREL_BENCH_CLI and a disposable loopback server")
	}
	target, err := url.Parse(os.Getenv("SOVREL_TEST_S3_ENDPOINT"))
	if err != nil || target.Scheme != "http" || target.Hostname() != "127.0.0.1" || target.Port() == "" || target.User != nil || target.Path != "" || target.RawQuery != "" {
		t.Fatal("requires a loopback test server")
	}
	// Only use disposable fixture credentials. Do not send ambient AWS
	// credentials or session tokens to a benchmark endpoint.
	t.Setenv("AWS_ACCESS_KEY_ID", "sovrelfixture")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "disposableFixture001")
	t.Setenv("AWS_SESSION_TOKEN", "")
	delay, err := time.ParseDuration(os.Getenv("SOVREL_BENCH_DELAY"))
	check(t, err)
	kind := os.Getenv("SOVREL_BENCH_SHAPE")
	root := t.TempDir()
	src := filepath.Join(root, "input")
	check(t, os.Mkdir(src, 0700))
	count, size := 40960, 1300
	var stream int64
	switch kind {
	case "small", "insert":
	case "bulk":
		count, size = 96, 1<<20
	case "large":
		count, size = 1, 96<<20
	case "stream":
		// Explicit opt-in. Stream reproducible, non-repeating test data
		// through a fixed buffer. Leave space for the source, local S3,
		// restore and scratch. A comparison retains eight destinations.
		gib, err := strconv.Atoi(os.Getenv("SOVREL_BENCH_GIB"))
		if err != nil || gib < 1 || gib > 100 {
			t.Fatal("stream requires SOVREL_BENCH_GIB=1..100")
		}
		copies := uint64(4)
		if os.Getenv("SOVREL_BENCH_COMPARE_READER") != "" {
			copies += 7
		}
		free, err := space.Available(root)
		check(t, err)
		if free < (uint64(gib)*copies+1)<<30 {
			t.Fatal("insufficient free disk for streaming test")
		}
		stream = int64(gib) << 30
		count, size = 1, 0
	case "sparse":
		count, size = 40960, 512
	default:
		t.Fatal("unknown shape")
	}
	data := make([]byte, size)
	for i := range count {
		if stream > 0 {
			f, err := os.OpenFile(filepath.Join(src, "00000"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			check(t, err)
			gen := prng.NewChaCha8([32]byte{1})
			_, err = io.CopyN(f, gen, stream)
			closeErr := f.Close()
			check(t, err)
			check(t, closeErr)
			continue
		}
		if kind != "sparse" || i%3 == 0 {
			for off := 0; off < len(data); off += 32 {
				h := sha256.Sum256(fmt.Appendf(nil, "%d/%d", i, off))
				copy(data[off:], h[:])
			}
		}
		check(t, os.WriteFile(filepath.Join(src, fmt.Sprintf("%05d", i)), data, 0600))
	}
	// Preserve the signed Host and conditional headers. Delay one response per
	// request, including metadata, without modifying or caching the body.
	proxy := httputil.NewSingleHostReverseProxy(target)
	var latency, requests, packs, reading, peak atomic.Int64
	var measuring atomic.Bool
	var up, down linkBudget
	ceiling := func(name string) int64 {
		value := os.Getenv(name)
		if value == "" {
			value = os.Getenv("SOVREL_BENCH_MBIT")
		}
		if value == "" {
			return 0
		}
		rate, err := strconv.ParseInt(value, 10, 32)
		if err != nil || rate < 1 || rate > 1000 {
			t.Fatal("body rate must be between 1 and 1000 Mbit/s")
		}
		return rate * 125000
	}
	up.bytesPerSecond = ceiling("SOVREL_BENCH_UP_MBIT")
	down.bytesPerSecond = ceiling("SOVREL_BENCH_DOWN_MBIT")
	t.Logf("HTTP body ceiling up=%d down=%d Mbit/s (0 means uncapped)", up.bytesPerSecond/125000, down.bytesPerSecond/125000)
	if down.bytesPerSecond > 0 {
		proxy.ModifyResponse = func(r *http.Response) error {
			if measuring.Load() && r.Body != http.NoBody {
				r.Body = limitedBody{r.Body, r.Request.Context(), &down}
			}
			return nil
		}
	}
	var lists, gets, puts, heads, pagePuts, pageBytes atomic.Int64
	reportCalls := func(stage string) {
		t.Logf("Calls %s list=%d get=%d put=%d head=%d", stage, lists.Swap(0), gets.Swap(0), puts.Swap(0), heads.Swap(0))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if measuring.Load() {
			switch r.Method {
			case http.MethodGet:
				if r.URL.Query().Has("list-type") {
					lists.Add(1)
				} else {
					gets.Add(1)
				}
			case http.MethodPut:
				puts.Add(1)
				if strings.Contains(r.URL.Path, "/pages/") {
					pagePuts.Add(1)
					pageBytes.Add(r.ContentLength)
				}
			case http.MethodHead:
				heads.Add(1)
			}
		}
		if strings.Contains(r.URL.Path, "/packs/") && (r.Method == "GET" || r.Method == "PUT") {
			if r.Method == "PUT" {
				packs.Add(1)
			}
			n := reading.Add(1)
			defer reading.Add(-1)
			for prev := peak.Load(); n > prev && !peak.CompareAndSwap(prev, n); prev = peak.Load() {
			}
		}
		if d := latency.Load(); d > 0 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Duration(d)):
			}
		}
		if up.bytesPerSecond > 0 && measuring.Load() && r.Body != http.NoBody {
			r.Body = limitedBody{r.Body, r.Context(), &up}
		}
		proxy.ServeHTTP(w, r)
	}))
	defer server.Close()
	repo := store.Config{Bucket: "sovreltest", Region: "us-east-1", Endpoint: target.String(), Prefix: "sovrel-bench/" + rand.Text(), PathStyle: true}
	s, err := store.New(t.Context(), repo)
	check(t, err)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		keys, e := s.List(ctx, "")
		if e != nil {
			t.Error(e)
			return
		}
		for _, k := range keys {
			if e = s.Delete(ctx, k); e != nil {
				t.Error(e)
			}
		}
	}()
	file := filepath.Join(root, "config.yaml")
	public := filepath.Join(root, "public.json")
	secret := filepath.Join(root, "secret")
	check(t, os.WriteFile(secret, []byte(rand.Text()+rand.Text()), 0600))
	cfg, err := json.Marshal(map[string]any{
		"host": "bench",
		"repository": map[string]any{
			"bucket": repo.Bucket, "region": repo.Region, "prefix": repo.Prefix,
			"endpoint": server.URL, "path_style": true,
		},
		"adaptive_workers": os.Getenv("SOVREL_BENCH_ADAPTIVE") == "1",
		"cache_dir":        filepath.Join(root, "cache"),
		"local_vault":      filepath.Join(root, "vault"),
		"secret_file":      secret, "secret_mode": "phrase",
		"recovery_public_key": public,
		"backups":             []any{map[string]any{"name": "tree", "alias": "tree", "path": src}},
	})
	check(t, err)
	check(t, os.WriteFile(file, cfg, 0600))
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), cli, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, e := cmd.Output()
		if e != nil {
			t.Fatalf("%v: %v %s", args, e, stderr.String())
		}
		return out
	}
	run("keygen", "--private", filepath.Join(root, "offline"), "--public", public)
	run("--config", file, "init")
	var first string
	stages := []string{"cold", "warm"}
	if kind == "insert" {
		stages = append(stages, "insert")
	}
	for _, stage := range stages {
		if stage == "insert" {
			check(t, os.WriteFile(filepath.Join(src, "-inserted"), []byte("inserted"), 0600))
		}
		requests.Store(0)
		packs.Store(0)
		peak.Store(0)
		measuring.Store(true)
		latency.Store(int64(delay))
		start := time.Now()
		out := run("--config", file, "backup", "--all", "--workers", "4")
		elapsed := time.Since(start)
		latency.Store(0)
		measuring.Store(false)
		var report struct {
			Snapshot string
			Stats    struct {
				Files    int   `json:"files"`
				Uploaded int64 `json:"uploaded_content_bytes"`
				Verified int64 `json:"downloaded_verification_bytes"`
			}
		}
		check(t, json.Unmarshal(bytes.TrimSpace(out), &report))
		expected := count
		if stage == "insert" {
			expected++
		}
		if peak.Load() > 4 || report.Snapshot == "" || report.Stats.Files != expected || report.Stats.Verified < report.Stats.Uploaded || (stage == "warm" && report.Stats.Uploaded != 0) {
			t.Fatalf("bad report %s", out)
		}
		t.Logf("Manifest %s PUTs=%d bytes=%d", stage, pagePuts.Swap(0), pageBytes.Swap(0))
		if stage == "cold" || stage == "insert" {
			first = report.Snapshot
		}
		reportCalls(stage)
		t.Logf("S3 %s %s %s %s %.3fs requests=%d packs=%d peak=%d uploaded=%d verified=%d", filepath.Base(cli), kind, delay, stage, elapsed.Seconds(), requests.Load(), packs.Load(), peak.Load(), report.Stats.Uploaded, report.Stats.Verified)
	}
	if reader := os.Getenv("SOVREL_BENCH_READER"); reader != "" {
		cli = reader
		t.Log("reading snapshots with", filepath.Base(cli))
	}
	// Keep the same link for both readers, including verification and restore.
	measureRead := func(stage string, args ...string) {
		down.payload.Store(0)
		down.calls.Store(0)
		down.late.Store(0)
		requests.Store(0)
		latency.Store(int64(delay))
		measuring.Store(true)
		start := time.Now()
		run(args...)
		elapsed := time.Since(start)
		measuring.Store(false)
		latency.Store(0)
		reportCalls(stage)
		if down.bytesPerSecond > 0 {
			t.Logf("Downlink %s bytes=%d waits=%d sum_late_ms=%.3f", stage, down.payload.Load(), down.calls.Load(), float64(down.late.Load())/1e6)
		}
		t.Logf("S3 %s %s %s %s %.3fs requests=%d", filepath.Base(cli), kind, delay, stage, elapsed.Seconds(), requests.Load())
	}
	digest := func(path string) string {
		f, e := os.Open(path)
		check(t, e)
		defer f.Close()
		h := sha256.New()
		_, e = io.Copy(h, f)
		check(t, e)
		return string(h.Sum(nil))
	}
	// Run both readers on this exact point, with fresh destinations and the
	// same body ceilings. Reverse the starting reader in the second block.
	readers := []string{cli}
	if other := os.Getenv("SOVREL_BENCH_COMPARE_READER"); other != "" {
		readers = []string{cli, other, other, cli, other, cli, cli, other}
	}
	for trial, reader := range readers {
		cli = reader
		measureRead("verify", "--config", file, "verify", "--full")
		dest := filepath.Join(root, fmt.Sprintf("restore-%d", trial))
		restored := count
		args := []string{"--config", file, "restore", first, "--to", dest}
		if os.Getenv("SOVREL_BENCH_SELECTIVE") == "1" {
			args = append(args, "--path", "tree/00000")
			restored = 1
		}
		measureRead("restore", args...)
		if kind == "insert" && os.Getenv("SOVREL_BENCH_SELECTIVE") != "1" {
			if digest(filepath.Join(src, "-inserted")) != digest(filepath.Join(dest, "tree", "-inserted")) {
				t.Fatal("missing insertion")
			}
		}
		for i := range restored {
			name := fmt.Sprintf("%05d", i)
			if digest(filepath.Join(src, name)) != digest(filepath.Join(dest, "tree", name)) {
				t.Fatal("restored file differs", name)
			}
		}
	}
}
