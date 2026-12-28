package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"sovrel.local/sovrel/internal/fleet"
)

// One monitor owns the budget. A compatibility retry is a separate POST
// against the same 40/minute server allowance. Leave room for local checks.
type heartbeatKey struct{}
type heartbeatBudget struct {
	times       [34]time.Time
	cursor      int
	skip, trial uint8
	probe       time.Time
}
type heartbeatDelay struct {
	wait   time.Duration
	remote bool
}

func (d heartbeatDelay) Error() string {
	if d.remote {
		return "console rate limited status reports (HTTP 429)"
	}
	return "status report deferred by local request budget"
}

func (b *heartbeatBudget) reserve(now time.Time) error {
	oldest := b.times[b.cursor]
	if delay := oldest.Add(time.Minute + time.Second).Sub(now); !oldest.IsZero() && delay > 0 {
		return heartbeatDelay{delay, false}
	}
	b.times[b.cursor] = now
	b.cursor = (b.cursor + 1) % len(b.times)
	return nil
}

// Negotiate only optional counters. Never cache an authorization decision,
// update state, command, folder grant or report body across heartbeats.
// The new envelope is negotiated first so a strict 2.1 server keeps
// receiving all file, retry and forecast counters it already understands.
const fileMetricsBit = 1 << 3

var optionalCounters = []func(*fleet.Report) bool{
	stripPerformance, stripDiscardedReads, stripRetries, stripFileMetrics, stripSQLCount, stripForecasts,
}

func (b *heartbeatBudget) prepare(r *fleet.Report, now time.Time) {
	b.trial = 0
	if !now.Before(b.probe) {
		b.skip = 0
	}
	for i, strip := range optionalCounters {
		if b.skip&(1<<i) != 0 {
			strip(r)
		}
	}
}
func (b *heartbeatBudget) accept(now time.Time) {
	if b.trial != 0 {
		b.skip |= b.trial
		b.probe = now.Add(2 * time.Minute)
	}
}
func rateDelay(value string, now time.Time) time.Duration {
	if s, err := strconv.ParseUint(value, 10, 31); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 15 * time.Second
}
func heartbeatReason(err error) string {
	var n net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "request timed out"
	case errors.Is(err, errPolicy):
		return "local policy or identity rejected"
	case errors.As(err, &n):
		return "network or TLS error"
	default:
		return "report rejected or local state unavailable"
	}
}
