package maint

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"
)

func TestVerificationCadence(t *testing.T) {
	const day = 24 * time.Hour
	start := time.Date(2026, 12, 1, 21, 32, 0, 0, time.UTC)
	s := cycle{Days: 30, Start: start}
	for _, tt := range []struct {
		name     string
		elapsed  int
		interval time.Duration
		want     int
	}{
		{"manual", 0, 0, 30},
		{"hourly", 0, time.Hour, 30},
		{"daily", 1, day, 29},
		{"weekly", 0, 7 * day, 5},
		{"missed two visits", 21, 7 * day, 2},
		{"late", 30, 7 * day, 1},
		{"fractional day", 0, 36 * time.Hour, 15},
		{"monthly", 0, 30 * day, 1},
		{"less often than cycle", 0, 60 * day, 1},
		{"clock moved backwards", -1, day, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := verificationVisits(s, start.Add(time.Duration(tt.elapsed)*day), tt.interval); got != tt.want {
				t.Fatalf("got %d remaining visits, want %d", got, tt.want)
			}
		})
	}
	// Count two consecutive cycles. Re-anchoring to the first visit of every
	// new cycle would stretch the second completion gap to 35 days.
	next, pending := start, 3000
	for i, want := range []int{600, 600, 600, 600, 600, 750, 750, 750, 750} {
		if s.Start.IsZero() {
			s.Start = next
		}
		n := verificationVisits(s, next, 7*day)
		quota := (pending + n - 1) / n
		if quota != want {
			t.Fatalf("weekly visit %d reads %d packs, want %d", i, quota, want)
		}
		pending -= quota
		if pending == 0 {
			s.Start = time.Time{}
			s.LastComplete = next
			pending = 3000
		}
		next = next.Add(7 * day)
	}
}

func TestVerificationCadencePackReads(t *testing.T) {
	r := setup(t)
	for i := range 10 {
		r.chunks(t, fmt.Sprintf("pack %d", i))
	}
	ctx := t.Context()
	cache := t.TempDir()
	verify := func(full bool, want int) {
		t.Helper()
		count := -1
		err := VerifyAtInterval(ctx, r.s, r.v, cache, 30, 7*24*time.Hour, full, func(done, total int) { count = done }, nil, 2)
		if err != nil || count != want {
			t.Fatalf("verified %d packs, want %d, err=%v", count, want, err)
		}
	}
	verify(false, 2)
	verify(false, 0)
	s, err := loadCycle(cache, r.v)
	if err != nil {
		t.Fatal(err)
	}
	s.Start = s.Start.AddDate(0, 0, -21)
	s.LastRun = s.Start.Format(time.DateOnly)
	if err = saveCycle(cache, r.v, s); err != nil {
		t.Fatal(err)
	}
	verify(false, 4) // remaining eight split over the current and final visits
	verify(true, 10)
}

func TestRollbackLedger(t *testing.T) {
	r := setup(t)
	verified := strings.Repeat("a", 64)
	commit := strings.Repeat("b", 64)
	state := cycle{Days: 30, Committed: map[string]bool{commit: true}, Checked: map[string]bool{verified: true}}
	write := func(b []byte) {
		t.Helper()
		raw, err := r.v.Seal(ledgerDomain, b)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeVerificationFile(r.dir, ledgerFile(r.dir, r.v), raw); err != nil {
			t.Fatal(err)
		}
	}
	compress := func(v any) []byte {
		t.Helper()
		var buf bytes.Buffer
		z := gzip.NewWriter(&buf)
		if err := json.NewEncoder(z).Encode(v); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	marshal := func(v any) []byte {
		t.Helper()
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	base := state
	base.Checked = nil
	extension := diskCycle{cycle: base, CheckedGzip: compress(state.Checked)}
	for name, fixture := range map[string][]byte{"v1": marshal(state), "whole gzip": compress(state), "extension": marshal(extension)} {
		t.Run(name, func(t *testing.T) {
			write(fixture)
			got, err := loadCycle(r.dir, r.v)
			if err != nil || !maps.Equal(got.Committed, state.Committed) || !maps.Equal(got.Checked, state.Checked) {
				t.Fatal("load", err)
			}
			if err := saveCycle(r.dir, r.v, got); err != nil {
				t.Fatal(err)
			}
			old := readRollbackLedger(t, r)
			if !maps.Equal(old.Committed, state.Committed) || !maps.Equal(old.Checked, state.Checked) {
				t.Fatal("lost ledger state after rollback")
			}
		})
	}
	for name, fixture := range map[string][]byte{
		"bad gzip":          marshal(diskCycle{cycle: base, CheckedGzip: []byte("bad")}),
		"two progress maps": marshal(diskCycle{cycle: state, CheckedGzip: extension.CheckedGzip}),
		"nested gzip":       compress(extension),
		"bad progress":      marshal(diskCycle{cycle: base, CheckedGzip: compress(42)}),
	} {
		t.Run(name, func(t *testing.T) {
			write(fixture)
			got, err := loadCycle(r.dir, r.v)
			if err == nil || !maps.Equal(got.Committed, state.Committed) {
				t.Fatal("failed to protect commits", err)
			}
		})
	}
	if _, err := inflateCycle(extension.CheckedGzip, 4); err == nil {
		t.Fatal("accepted oversized expansion")
	}
}

// The v0.4.6 reader authenticates with the original domain and unmarshals
// directly into cycle. It cannot consume compressed payloads.
func readRollbackLedger(t *testing.T, r repository) cycle {
	t.Helper()
	data, err := os.ReadFile(ledgerFile(r.dir, r.v))
	if err != nil || len(data) > maxCycleLedgerSize {
		t.Fatal("v1 file limit", err)
	}
	raw, err := r.v.Open(ledgerDomain, data)
	if err != nil {
		t.Fatal(err)
	}
	var state cycle
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestRollbackLedgerMissingCommit(t *testing.T) {
	r := setup(t)
	s := cycle{Days: 30, Committed: map[string]bool{strings.Repeat("a", 64): true}}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if _, err := z.Write([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(diskCycle{cycle: s, CheckedGzip: buf.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := r.v.Seal(ledgerDomain, b)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeVerificationFile(r.dir, ledgerFile(r.dir, r.v), raw); err != nil {
		t.Fatal(err)
	}
	old := readRollbackLedger(t, r)
	if !maps.Equal(old.Committed, s.Committed) {
		t.Fatal("old reader lost committed snapshot")
	}
	if err := Verify(t.Context(), r.s, r.v, r.dir, 30, true); err == nil || !strings.Contains(err.Error(), "disappeared") {
		t.Fatal("full verification overlooked missing commit", err)
	}
	if ok, err := latched(t.Context(), r.s); !ok || err != nil {
		t.Fatal("missing commit not latched", err)
	}
	if _, err := os.Stat(ledgerFile(r.dir, r.v)); errors.Is(err, os.ErrNotExist) {
		t.Fatal("lost previous checkpoint")
	}
}
