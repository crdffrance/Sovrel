package app

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
)

// Share the budget between workers, with cancellation for long waits.
type transferPacer struct {
	mu    sync.Mutex
	rate  int64
	hours rateHours
	next  time.Time
}

func (p *transferPacer) wait(ctx context.Context, n int) error {
	if p.rate <= 0 || n <= 0 || !p.hours.active(time.Now()) {
		return ctx.Err()
	}
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	p.next = p.next.Add(time.Duration(float64(n) / float64(p.rate) * float64(time.Second)))
	until := p.next
	p.mu.Unlock()
	t := time.NewTimer(time.Until(until))
	defer t.Stop()
	select {
	case <-t.C:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Limit local chunk processing as well as repository concurrency. Sampling
// at job start avoids changing the worker pool in the middle of a backup.
// Batch tiny files so one timer is not needed for every small source.
func quietBackup(ctx context.Context, c Config, cmd string, now time.Time, opt *model.Options) bool {
	if !c.QuietBackup || cmd != "backup" || !isScheduledTask(ctx) {
		return false
	}
	hours, err := parseRateHours(c.RateHours)
	if err != nil || !hours.active(now) {
		return false
	}
	pace := &transferPacer{rate: 16 << 20}
	pending := 0
	opt.PaceSource = func(ctx context.Context, n int) error {
		pending += n
		if pending < 128<<10 {
			return ctx.Err()
		}
		size := pending
		pending = 0
		return pace.wait(ctx, size)
	}
	return true
}

func cpuBudget(ctx context.Context, limit int) int {
	cores := runtime.GOMAXPROCS(0)
	n := min(limit, max(1, cores-1), max(1, int(parallel.MemoryBudget()/(128<<20))))
	var load string
	battery := false
	switch runtime.GOOS {
	case "linux":
		raw, _ := os.ReadFile("/proc/loadavg")
		load = string(raw)
		for _, name := range []string{"BAT0", "BAT1"} {
			status, _ := os.ReadFile("/sys/class/power_supply/" + name + "/status")
			battery = battery || strings.TrimSpace(string(status)) == "Discharging"
		}
	case "darwin":
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, _ := exec.CommandContext(probe, "/usr/bin/pmset", "-g", "batt").Output()
		battery = strings.Contains(string(raw), "Battery Power")
		raw, _ = exec.CommandContext(probe, "/usr/sbin/sysctl", "-n", "vm.loadavg").Output()
		load = strings.TrimLeft(string(raw), "{ ")
	case "windows":
		if windowsConstrained(ctx) {
			return 1
		}
	}
	if battery {
		return 1
	}
	if v := strings.Fields(load); len(v) > 0 {
		if x, e := strconv.ParseFloat(v[0], 64); e == nil && x >= float64(cores)*.8 {
			return 1
		}
	}
	return n
}

func adaptiveWorkers(ctx context.Context, c Config, limit int) int {
	n := cpuBudget(ctx, limit)
	if state, e := readDaemonState(c.CacheDir); e == nil && state.LastError != "" {
		n = min(n, 2)
	}
	return n
}
