package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type perfRun struct {
	CPU      float64            `json:"cpu_ms"`
	Heap     uint64             `json:"heap_bytes_at_end"`
	Stages   map[string]float64 `json:"spans_ms,omitempty"`
	Dominant string             `json:"largest_measured_span,omitempty"`
	Phase    string             `json:"phase"`
	Elapsed  float64            `json:"elapsed_ms"`
	Read     int64              `json:"source_bytes"`
	Sent     int64              `json:"content_bytes"`
	Metadata int64              `json:"metadata_bytes"`
	Details  []string           `json:"details,omitempty"`
}
type perfReport struct {
	SyncMS   []float64 `json:"local_sync_ms"`
	Version  string    `json:"version"`
	Platform string    `json:"platform"`
	Files    int       `json:"files"`
	Workers  int       `json:"workers"`
	Runs     []perfRun `json:"runs"`
	RemoteMS []float64 `json:"repository_read_ms,omitempty"`
}

func msSince(start time.Time) float64 { return float64(time.Since(start)) / float64(time.Millisecond) }

func benchmark(ctx context.Context, config string, args []string, out, log io.Writer) (err error) {
	fs := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	fs.SetOutput(log)
	count := fs.Int("files", 3200, "generated 2 KiB files (100-100000, multiples of 100)")
	workers := fs.Int("workers", 4, "worker limit (1-16)")
	js := fs.Bool("json", false, "machine-readable report")
	remote := fs.Bool("repository", false, "also time three read-only fetches of the configured repository header")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if fs.NArg() != 0 || *count < 100 || *count > 100000 || *count%100 != 0 || *workers < 1 || *workers > 16 {
		return errors.New("use benchmark [--files 100..100000 in multiples of 100] [--workers 1..16] [--repository] [--json]")
	}
	r := perfReport{Version: Version, Platform: runtime.GOOS + "/" + runtime.GOARCH, Files: *count, Workers: *workers}
	if *remote {
		cfg, e := readConfig(config)
		if e != nil {
			return e
		}
		if e = validateRootOperationState(cfg); e != nil {
			return e
		}
		if e = r.repository(ctx, cfg.Repository); e != nil {
			return e
		}
	}
	dir, e := os.MkdirTemp("", "sovrel-benchmark-*")
	if e != nil {
		return e
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if e = space.Check(dir, 128<<20+uint64(*count)*24576); e != nil {
		return e
	}
	if !*js {
		fmt.Fprintf(out, "Sovrel %s · %s · %d generated files × 2 KiB · %d workers\nTemporary local repository · AES-256-GCM · time in ms\n", Version, r.Platform, r.Files, r.Workers)
	}
	if e = r.local(ctx, dir); e != nil {
		return e
	}
	if *js {
		return json.NewEncoder(out).Encode(r)
	}
	fmt.Fprintf(out, "Temporary disk · 4 KiB write + sync median %.2f ms (5 samples)\n", r.SyncMS[2])
	for _, p := range r.Runs {
		fmt.Fprintf(out, "%-23s %10.2f", p.Phase, p.Elapsed)
		if p.Read+p.Sent+p.Metadata != 0 {
			fmt.Fprintf(out, "    read %d B · stored %d B · metadata %d B", p.Read, p.Sent, p.Metadata)
		}
		fmt.Fprintf(out, " · CPU %.1f ms · heap %.1f MiB\n", p.CPU, float64(p.Heap)/(1<<20))
		if p.Dominant != "" {
			fmt.Fprintf(out, "  Largest measured component: %s (%.2f ms)\n", p.Dominant, p.Stages[p.Dominant])
		}
		for _, s := range p.Details {
			fmt.Fprintln(out, "  "+s)
		}
	}
	if len(r.RemoteMS) > 0 {
		samples := slices.Clone(r.RemoteMS)
		slices.Sort(samples)
		fmt.Fprintf(out, "Repository header GET · median %.2f ms (3 requests)\n", samples[1])
	}
	fmt.Fprintln(out, "Full verification and byte comparison passed. Timing spans overlap.")
	return nil
}

func (r *perfReport) repository(ctx context.Context, c store.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	s, err := store.OpenReadOnly(ctx, c)
	if err != nil {
		return err
	}
	if cl, ok := s.(io.Closer); ok {
		defer cl.Close()
	}
	for range 3 {
		start := time.Now()
		if _, err = s.Get(ctx, "repo/recovery-v1"); err != nil {
			return err
		}
		r.RemoteMS = append(r.RemoteMS, msSince(start))
	}
	return nil
}

func (p *perfRun) finish(start time.Time, cpu time.Duration) {
	p.Elapsed = msSince(start)
	p.CPU = float64(max(0, processTime()-cpu)) / 1e6
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	p.Heap = mem.HeapAlloc
}
func (p *perfRun) spans(d map[string]time.Duration) {
	p.Stages = make(map[string]float64, len(d))
	for name, value := range d {
		p.Stages[name] = float64(value) / 1e6
		if name != "scan_pipeline" && name != "finalize" && value > d[p.Dominant] {
			p.Dominant = name
		}
	}
}

func (r *perfReport) local(ctx context.Context, dir string) error {
	path := func(name string) string { return filepath.Join(dir, name) }
	if e := ctx.Err(); e != nil {
		return e
	}
	probe, e := os.OpenFile(path("sync-test"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	var block [4096]byte
	for range 5 {
		rand.Read(block[:])
		start := time.Now()
		if _, e = probe.Write(block[:]); e == nil {
			e = probe.Sync()
		}
		if e != nil {
			probe.Close()
			return e
		}
		r.SyncMS = append(r.SyncMS, msSince(start))
	}
	if e = probe.Close(); e != nil {
		return e
	}
	slices.Sort(r.SyncMS)
	s, e := store.New(ctx, store.Config{LocalPath: path("repo")})
	if e != nil {
		return e
	}
	if cl, ok := s.(io.Closer); ok {
		defer cl.Close()
	}
	if e = vault.Keygen(path("private"), path("public")); e != nil {
		return e
	}
	var secret [32]byte
	rand.Read(secret[:])
	if e = os.WriteFile(path("secret"), secret[:], 0600); e != nil {
		return e
	}
	if e = privatefile.Restrict(path("secret"), 0600); e != nil {
		return e
	}
	v, e := vault.Init(ctx, s, path("vault"), path("secret"), path("public"), false)
	if e != nil {
		return e
	}
	opt := model.Options{Host: "benchmark", CacheDir: path("cache"), Workers: r.Workers, StreamManifest: true, Compression: "auto"}
	job := model.Job{Name: "benchmark", Roots: []model.Root{{Name: "files", Path: path("input")}}}
	name := func(i int) string { return fmt.Sprintf("d%05d/f%08d", i/1024, i) }
	body := func(i, rev int) []byte {
		h := sha256.Sum256([]byte(fmt.Sprintf("%d/%d", i, rev)))
		return bytes.Repeat(h[:], 64)
	}
	var snapshot string
	for phase, label := range []string{"Initial backup", "Unchanged", "1% changed"} {
		if phase != 1 {
			step := 1
			if phase == 2 {
				step = 100
			}
			for i := 0; i < r.Files; i += step {
				if e = ctx.Err(); e != nil {
					return e
				}
				dest := filepath.Join(path("input"), name(i))
				if phase == 0 && i%1024 == 0 {
					if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
						return e
					}
				}
				if e = os.WriteFile(dest, body(i, phase), 0600); e != nil {
					return e
				}
			}
		}
		p := perfRun{Phase: label}
		opt.Timings = p.spans
		cpu := processTime()
		opt.Debug = func(s string) {
			if strings.HasPrefix(s, "Cache hints:") || strings.HasPrefix(s, "Backup timings:") {
				p.Details = append(p.Details, s)
			}
		}
		start := time.Now()
		snap, stats, err := engine.Backup(ctx, s, v, opt, job)
		if err != nil {
			return err
		}
		if stats.Files != int64(r.Files) || stats.SkippedSourceEntries+stats.SkippedLockedFiles != 0 {
			return errors.New("incomplete benchmark snapshot")
		}
		snapshot = snap.ID
		p.finish(start, cpu)
		p.Read, p.Sent, p.Metadata = stats.ReadBytes, stats.UploadedBytes, stats.MetadataBytes
		r.Runs = append(r.Runs, p)
	}
	cpu, start := processTime(), time.Now()
	if e = maint.Verify(ctx, s, v, opt.CacheDir, 30, true, r.Workers); e != nil {
		return e
	}
	p := perfRun{Phase: "Full verification"}
	p.finish(start, cpu)
	r.Runs = append(r.Runs, p)
	cpu, start = processTime(), time.Now()
	if e = maint.Restore(ctx, s, v, snapshot, "", path("result"), r.Workers); e != nil {
		return e
	}
	p = perfRun{Phase: "Full restore"}
	p.finish(start, cpu)
	r.Runs = append(r.Runs, p)
	for i := range r.Files {
		if e = ctx.Err(); e != nil {
			return e
		}
		actual, err := os.ReadFile(filepath.Join(path("result"), "files", name(i)))
		if err != nil {
			return err
		}
		rev := 0
		if i%100 == 0 {
			rev = 2
		}
		if !bytes.Equal(actual, body(i, rev)) {
			return fmt.Errorf("benchmark restore mismatch at %s", name(i))
		}
	}
	return nil
}
