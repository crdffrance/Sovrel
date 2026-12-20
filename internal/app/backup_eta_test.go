package app

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestBackupEstimatedTime(t *testing.T) {
	for _, term := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var out bytes.Buffer
			p := newBackupProgress(&out, "home", 4000, 400<<20)
			p.terminal, p.approx = term, true
			p.update(model.Stats{})
			if strings.Contains(out.String(), "ETA") {
				t.Fatal(out.String())
			}
			out.Reset()
			time.Sleep(30 * time.Second)
			// Even with zero uploaded content we should see the real rate.
			p.update(model.Stats{Files: 1200, ProcessedBytes: 100 << 20, ReusedBytes: 100 << 20})
			got := out.String()
			for _, want := range []string{"~25.00%", "ETA ~1m30s", "dedup 100%", "1200/~4000 files"} {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %s: %q", want, got)
				}
			}
			out.Reset()
			time.Sleep(30 * time.Second)
			p.update(model.Stats{Files: 1200, ProcessedBytes: 100 << 20})
			if strings.Contains(out.String(), "ETA") {
				t.Fatal(out.String())
			}
		})
	}
}

func TestBackupTimeLimits(t *testing.T) {
	p := newBackupProgress(io.Discard, "home", 44374741, 4384)
	p.approx = true
	at := p.start.Add(103 * time.Second)
	p.forecast.sample(at, p.start, 103, false)
	st := model.Stats{ProcessedBytes: 103, Files: 1821239}
	_, got := p.projection(st, at)
	if got != "~2.35%  ETA ~1h11m" {
		t.Fatal(got)
	}
	p.last = at
	for _, width := range []int{64, 80, 120, 190} {
		line := p.liveLine(st, width, "Backing up", "103 B / ~4.3 KiB", "1821239/~44374741 files", "1869 files/s")
		if !strings.Contains(line, got) || len(line) >= width {
			t.Fatalf("%d: %s", width, line)
		}
	}
	st.PackWait = transferIdleTimeout
	if _, got = p.projection(st, at); strings.Contains(got, "ETA") {
		t.Fatal(got)
	}
	st.PackWait = 0
	st.ProcessedBytes = 4384
	if _, got = p.projection(st, at); got != "~99.99%" {
		t.Fatal(got)
	}
	st.ProcessedBytes++
	if _, got = p.projection(st, at); got != "estimate exceeded" {
		t.Fatal(got)
	}
	p.forecast.sample(at.Add(time.Second), p.start, 1, false)
	if p.forecast.perSecond != 0 {
		t.Fatal("retry retained stale rate")
	}
	p.bytes = 0
	p.files = 100
	st = model.Stats{Files: 25}
	p.forecast.sample(at, p.start, 0, true)
	at = at.Add(5 * time.Second)
	p.forecast.sample(at, p.start, 25, true)
	if _, got = p.projection(st, at); got != "~25.00% files  ETA ~15s" {
		t.Fatal(got)
	}
	p.files = 0
	if n, got := p.projection(st, at); n != -1 || got != "" {
		t.Fatalf("unknown inventory: %d %q", n, got)
	}
}

func TestOverallFileForecast(t *testing.T) {
	cache := t.TempDir()
	opt := model.Options{Host: "test"}
	jobs := []model.Job{{Name: "first"}, {Name: "second"}, {Name: "third"}}
	if futureJobBytes(cache, jobs, opt) != nil {
		t.Fatal("guessed future job sizes")
	}
	for i, j := range jobs {
		newFileInventory(cache, j, opt, newRunLog(io.Discard)).save(progressEstimate{Files: 1, Bytes: int64((i + 1) * 100)})
	}
	future := futureJobBytes(cache, jobs, opt)
	if len(future) != 3 || future[0] != 500 || future[1] != 300 || future[2] != 0 {
		t.Fatal(future)
	}
	p := newBackupProgress(io.Discard, "second", 1, 200)
	p.approx, p.overall, p.before, p.after = true, true, 100, future[1]
	now := p.start.Add(10 * time.Second)
	p.forecast.sample(now, p.start, 100, false)
	if _, got := p.projection(model.Stats{ProcessedBytes: 100}, now); got != "Overall ~33.33%  ETA ~40s" {
		t.Fatal(got)
	}
	jobs[1].Database = &model.Database{}
	if futureJobBytes(cache, jobs, opt) != nil {
		t.Fatal("mixed SQL with file rates")
	}
}

func TestETAIncludesOutstandingPacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		p := newBackupProgress(&out, "docs", 0, 128<<20)
		p.terminal, p.approx = true, true
		time.Sleep(2 * time.Second)
		p.update(model.Stats{ProcessedBytes: 40 << 20, PendingPackBytes: 40 << 20})
		if strings.Contains(out.String(), "ETA") {
			t.Fatal("extrapolated unverified burst", out.String())
		}
		out.Reset()
		time.Sleep(2 * time.Second)
		p.update(model.Stats{ProcessedBytes: 72 << 20, PendingPackBytes: 40 << 20, PackWait: time.Second})
		if !strings.Contains(out.String(), "~56.25%  ETA ~12s") {
			t.Fatal(out.String())
		}
	})
}

func TestETAWarmup(t *testing.T) {
	p := newBackupProgress(io.Discard, "docs", 0, 128<<20)
	st := model.Stats{ProcessedBytes: 40 << 20, PendingPackBytes: 32 << 20}
	for i := 1; i <= 2; i++ {
		now := p.start.Add(time.Duration(4*i) * time.Second)
		p.forecast.sample(now, p.start, settledWork(st, false), false)
		_, label := p.projection(st, now)
		if i == 1 && strings.Contains(label, "ETA") {
			t.Fatal(label)
		}
		if i == 2 && !strings.Contains(label, "ETA ~17s") {
			t.Fatal(label)
		}
		st.ProcessedBytes += 32 << 20
	}
}
