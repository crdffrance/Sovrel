package engine

import (
	"context"
	"database/sql"
	"fmt"
	"runtime"
	"time"

	"sovrel.local/sovrel/internal/parallel"
)

// A connection-local ceiling, not a reservation. Leave memory for the OS
// file cache, other plans and pack workers. Shrink at checkpoint boundaries.
func cacheKiB(memory uint64) int {
	return max(1024, min(512*1024, int(memory/(32*1024))))
}
func (c *cache) tuneCache(ctx context.Context, conn *sql.DB, now time.Time, memory uint64) error {
	if now.Before(c.nextTuning) {
		return nil
	}
	c.nextTuning = now.Add(10 * time.Second)
	// SQLite uses a floor and a tolerance band. Recheck the independent
	// Go-side membership budget even when SQLite needs no adjustment.
	c.residentLimit = residentLimit(memory)
	if len(c.small) > c.residentLimit {
		c.small = nil
	}
	// A read-only pass may not register another pack. Release oversized
	// negative hints at this checkpoint, even on an unchanged tree.
	c.filter.shrink(2 * c.residentLimit)
	if !c.sortedPending && c.residentLimit < 1<<19 {
		c.denseStage = denseStage{}
	}
	for i := range c.member.parts {
		if len(c.member.parts[i].words) > 2*c.residentLimit/filterShards {
			c.member.parts[i] = chunkFilter{}
		}
	}
	budget := cacheKiB(memory)
	// File walks stream encrypted hint pages once. Avoid keeping a second
	// large copy in SQLite alongside the OS cache and active manifest pages.
	// Preserve the checkpoint threshold and the ordinary SQL/capture budget.
	if c.streamFiles {
		budget = min(budget, max(32<<10, int(memory/(128*1024))))
	}
	if c.cacheBudget != 0 && budget > c.cacheBudget*3/4 && budget < c.cacheBudget*5/4 {
		return nil
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA cache_size=-%d", budget)); err != nil {
		return err
	}
	c.cacheBudget = budget
	return nil
}

type resourceSample struct {
	dev                        string
	at                         time.Time
	ticks                      uint64
	busySamples                int
	memoryPressure, ioPressure bool
}

func (r *resourceSample) activity(now time.Time, ticks uint64) int64 {
	prior, elapsed := r.ticks, now.Sub(r.at).Milliseconds()
	first := r.at.IsZero()
	r.ticks, r.at = ticks, now
	if first || ticks < prior || elapsed <= 0 {
		return 0
	}
	return min(100, int64((ticks-prior)*100/uint64(elapsed)))
}

func adjustReaders(previous, limit int, slow, congested bool) int {
	if congested {
		return 1
	}
	if previous == 0 {
		return limit
	}
	if slow {
		return max(1, min(limit, previous/2))
	}
	return min(limit, previous+1)
}

func (r *resourceSample) sustainedBusy(busy int64) bool {
	// A busy device can still be delivering low-latency reads. Avoid
	// repeatedly halving the queue for isolated spikes in activity.
	if busy >= 92 {
		r.busySamples = min(r.busySamples+1, 2)
	} else {
		r.busySamples = 0
	}
	return r.busySamples >= 2
}

func payloadBudget(previous int64, workers int, available uint64, pressure bool) int64 {
	// Limit uncompressed queued content, leaving room for encryption,
	// compression, verification, OS caches and other plans. Always allow
	// a single pack, even if its final chunk crosses the target size.
	const perPack = targetPack + maxChunk
	limit := int64(max(1, min(workers, int(available/(96<<20))))) * perPack
	if pressure {
		return perPack
	}
	if previous > 0 {
		return min(limit, previous+perPack)
	}
	return limit
}

// The writer owns sampling. No probing the source volume, benchmark writes
// or timers per file. A slow read batch is a portable backpressure signal.
func (b *writer) observeReadBatch(count int, elapsed time.Duration) {
	if count == 0 {
		return
	}
	if elapsed > time.Duration(max(8, count))*4*time.Millisecond {
		b.slowRead = true
		b.nextBudget = time.Time{}
	}
	if count >= 32 && elapsed <= time.Duration(count)*500*time.Microsecond {
		b.fastBatches = min(3, b.fastBatches+1)
	} else {
		b.fastBatches = 0
	}
}
func (b *writer) localReadsFast() bool {
	return b.fastBatches >= 3 && !b.slowRead && !b.stats.MemoryPressure && !b.stats.IOPressure
}

func (b *writer) sampleResources() {
	if !b.nextBudget.IsZero() && time.Until(b.nextBudget) > 0 {
		return
	}
	now := time.Now()
	budget := parallel.MemoryBudget()
	load, busy := b.activity.sample(now, b.opt.CacheDir)
	b.stats.DiskBusyPercent = busy
	b.stats.MemoryPressure = b.activity.memoryPressure || budget < 128<<20
	b.stats.IOPressure = b.activity.ioPressure
	b.packBudget = payloadBudget(b.packBudget, cap(b.packResults), budget, b.stats.MemoryPressure)
	readLimit := cap(b.packResults)
	if b.readbacks != nil {
		readLimit -= cap(b.readbacks)
	}
	limit := readerLimit(readLimit, runtime.GOMAXPROCS(0), budget)
	saturated := b.activity.sustainedBusy(busy) && !b.localReadsFast()
	b.readers = adjustReaders(b.readers, limit, b.slowRead || saturated, load)
	// On a continuously active SSD retain a second outstanding read when
	// latency is low. PSI, low memory and a slow batch always win.
	if saturated && !load && !b.slowRead && limit >= 2 {
		b.readers = max(2, b.readers)
	}
	b.slowRead = false
	interval := 5 * time.Second
	if load || saturated || b.readers < limit {
		interval = time.Second
	}
	b.nextBudget = now.Add(interval)
}

// SQLCompressionLimit only adjusts the optional best-effort stage.
// Do not delay locked exports or alter transaction semantics.
func SQLCompressionLimit(limit int) int {
	var sample resourceSample
	if pressure, _ := sample.sample(time.Now(), ""); pressure {
		return 1
	}
	return limit
}

// A second walk for the ETA must not compete with the backup on a saturated
// disk. Only the optional background inventory yields, never the main walk.
type inventoryPacer struct {
	activity resourceSample
	next     time.Time
	slow     bool
}

func (p *inventoryPacer) yield(ctx context.Context, dir string) error {
	now := time.Now()
	if !now.Before(p.next) {
		pressure, busy := p.activity.sample(now, dir)
		p.slow = pressure || busy >= 92 || parallel.MemoryBudget() < 128<<20
		p.next = now.Add(5 * time.Second)
	}
	if !p.slow {
		return ctx.Err()
	}
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
