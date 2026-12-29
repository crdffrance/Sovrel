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

func TestSingleTreeForecastSkewAndPendingPacks(t *testing.T) {
	p := newBackupProgress(io.Discard, "home", 0, 0)
	p.single, p.approx = true, true
	st := model.Stats{Files: 30000, ProcessedBytes: 800 << 20, PendingChunks: 5000}
	at := p.start.Add(10 * time.Second)
	_, _, files := p.work(st)
	p.forecast.sample(at, p.start, settledWork(st, files), files)
	if n, label := p.projection(st, at); n != -1 || label != "" {
		t.Fatal("invented progress", n, label)
	}
	p.files = 100000
	{
		p.bytes = 0
		f := p.project(st, at)
		if f.Overall || !f.ByFiles || f.Done != 30000 || f.Total != 100000 || f.ETASeconds != 30 {
			t.Fatal(f)
		}
		if n, label := p.projection(st, at); n != 30 || label != "Overall ~30.00% files  ETA ~30s" {
			t.Fatal(n, label)
		}
	}
	p.bytes = 1 << 30
	if got := p.project(st, at); got.ByFiles || got.Done != st.ProcessedBytes || got.ETASeconds != 0 {
		t.Fatal("stale file rate after volume appeared", got)
	}
	p.bytes = 0
	st.PendingChunks = st.Files
	if f := p.project(st, at); f.ETASeconds != 0 {
		t.Fatal(f)
	}
	st.PendingChunks = 0
	st.Files = 100000
	if n, label := p.projection(st, at); n != 99 || strings.Contains(label, "100%") {
		t.Fatal(n, label)
	}
	st.Files++
	if n, label := p.projection(st, at); n != -1 || label != "estimate exceeded" {
		t.Fatal(n, label)
	}
	p.bytes = 10 << 30
	if _, _, files := p.work(st); files {
		t.Fatal("large files should use byte rates")
	}
}

func TestFirstEstimatePrintedBeforePeriodicLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var buf bytes.Buffer
		p := newBackupProgress(&buf, "tree", 1000000, 0)
		p.single, p.approx = true, true
		p.update(model.Stats{})
		time.Sleep(2 * time.Second)
		p.update(model.Stats{Files: 20000})
		if !strings.Contains(buf.String(), "Overall ~2.00% files  ETA ~1m38s") {
			t.Fatal(buf.String())
		}
		buf.Reset()
		time.Sleep(time.Second)
		p.update(model.Stats{Files: 30000})
		if buf.Len() != 0 {
			t.Fatal("log flooded", buf.String())
		}
	})
}

func TestForecastBetweenPacks(t *testing.T) {
	p := newBackupProgress(io.Discard, "home", 100000, 100000000)
	p.single = true
	begin := time.Unix(1000, 0)
	p.start = begin
	var st model.Stats
	for i := int64(0); i <= 50; i++ {
		st = model.Stats{Files: i * 100, ProcessedBytes: i * 50000, PendingChunks: i % 10 * 100, PendingPackBytes: i % 10 * 50000}
		now := begin.Add(time.Duration(i) * time.Second)
		p.forecast.sample(now, begin, settledWork(st, true), true)
		p.history.observe(now, st)
		if i == 49 {
			f := p.project(st, now)
			if f.ETASeconds != 2401 {
				t.Fatalf("expected slower byte forecast over 49s between verified packs, got %+v", f)
			}
			if p.project(st, now.Add(transferIdleTimeout)).ETASeconds != 0 {
				t.Fatal("stale throughput")
			}
			st.PackWait = transferIdleTimeout
			if p.project(st, now).ETASeconds != 0 {
				t.Fatal("stalled upload retained ETA")
			}
		}
	}
	p.history.observe(begin.Add(time.Minute), model.Stats{Files: 1})
	if n := p.history.estimate(begin.Add(time.Minute), st, p.files, p.bytes); n != 0 {
		t.Fatal("stale retry history", n)
	}
}

func TestLargeTreeShowsSkewWithoutInventingProgress(t *testing.T) {
	p := newBackupProgress(io.Discard, "home", 44_000_000, 460<<30)
	p.single, p.approx = true, true
	st := model.Stats{Files: 11_000_000, ProcessedBytes: 46 << 30}
	n, label := p.projection(st, p.start)
	if n != 10 || label != "Overall ~10.00% bytes · 25.00% files" {
		t.Fatal(n, label)
	}
	p.bytes = 0
	if _, label = p.projection(st, p.start); strings.Contains(label, "bytes") {
		t.Fatal(label)
	}
}

func TestLargeFileCountOnlyForecast(t *testing.T) {
	// Replay a count-only inventory after millions of cache hits. Pending
	// chunks fluctuate but not a single additional file has completed.
	p := newBackupProgress(io.Discard, "home", 44627434, 0)
	p.single, p.approx = true, true
	now := p.start.Add(time.Hour)
	st := model.Stats{Files: 44615332, ProcessedBytes: 402 << 30}
	p.observeWork(st, now, true)
	st.FileStart, st.FileSize = st.ProcessedBytes, 1024<<20
	for i := int64(0); i <= 120; i++ {
		now = now.Add(time.Second)
		st.PendingChunks = 50 - i%19
		st.PendingPackBytes = (i % 10) * 4 << 20
		st.ProcessedBytes = st.FileStart + i*4<<20
		p.observeWork(st, now, true)
		if got := p.project(st, now); got.ETASeconds != 0 || !got.ByFiles {
			t.Fatalf("reported file time as overall ETA at %d: %+v", i, got)
		}
		if i < 30 && p.fileETA(st, now) != 0 {
			t.Fatal("predicted from an incomplete sample")
		}
	}
	if _, label := p.projection(st, now); label != "Volume unknown · ~99.97% files · file 46.9% · file ETA ~2m16s · overall ETA pending" {
		t.Fatal(label)
	}
	p.files = 0
	if _, label := p.projection(st, now); label != "file 46.9% · file ETA ~2m16s" {
		t.Fatal(label)
	}
	for _, d := range []time.Duration{-time.Second, transferIdleTimeout} {
		if p.fileETA(st, now.Add(d)) != 0 {
			t.Fatal("retained stale sample")
		}
	}
	st.PackWait = transferIdleTimeout
	if p.fileETA(st, now) != 0 {
		t.Fatal("waiting for pack")
	}
	st.PackWait = 0
	st.ProcessedBytes = st.FileStart
	p.observeWork(st, now.Add(time.Second), true)
	if p.fileETA(st, now.Add(time.Second)) != 0 {
		t.Fatal("retained rate after retry")
	}
}

func TestLargeFileForecastWithByteInventory(t *testing.T) {
	for _, single := range []bool{true, false} {
		p := newBackupProgress(io.Discard, "home", 44000000, 402<<30)
		p.single, p.overall = single, !single
		st := model.Stats{Files: 43000000, FileStart: 400 << 30, FileSize: 1 << 30}
		if !single {
			p.before, p.after = 1<<30, 1<<30
		}
		var now time.Time
		for i := int64(0); i <= 60; i++ {
			now = p.start.Add(time.Duration(i) * time.Second)
			st.ProcessedBytes = st.FileStart + i*8<<20
			st.PendingPackBytes = (i % 8) * 8 << 20
			st.PendingChunks = 70 - i
			_, _, byFiles := p.work(st)
			p.observeWork(st, now, byFiles)
		}
		// 448 MiB accepted in 60s, 32 MiB awaiting readback.
		want := int64(215)
		if !single {
			want = 352
		}
		if got := p.project(st, now); got.ETASeconds != want || got.ByFiles {
			t.Fatalf("single=%v %+v", single, got)
		}
		p.bytes = st.FileStart + st.FileSize - 1
		if got := p.project(st, now); got.ETASeconds != 0 {
			t.Fatal("exhausted inventory", got)
		}
		st.FileStart += st.FileSize
		st.ProcessedBytes = st.FileStart
		p.observeWork(st, now.Add(time.Second), single)
		if p.fileETA(st, now.Add(time.Second)) != 0 {
			t.Fatal("used previous file rate")
		}
	}
}
