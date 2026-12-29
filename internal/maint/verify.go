package maint

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type cycle struct {
	Days         int             `json:"days"`
	Committed    map[string]bool `json:"committed"`
	Start        time.Time       `json:"start"`
	LastComplete time.Time       `json:"last_complete"`
	LastRun      string          `json:"last_run"`
	Checked      map[string]bool `json:"checked"`
}

const ledgerDomain = "local/verification-cycle/v1"
const maxCycleLedgerSize = 64 << 20
const maxExpandedCycleSize = 4 * maxCycleLedgerSize

// The sealed JSON must remain readable after rollback. Never hide the list
// of previously authenticated commits in a field that a v1 reader ignores.
// Only the resumable progress may use an extension: older readers safely
// recheck those packs, with the original history and deadline still intact.
type diskCycle struct {
	cycle
	CheckedGzip []byte `json:"checked_gzip,omitempty"`
}

func inflateCycle(data []byte, limit int) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	out, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(out) > limit {
		return nil, errors.New("verification ledger expands beyond its size limit")
	}
	return out, nil
}

func ledgerFile(dir string, v *vault.Vault) string {
	return filepath.Join(dir, "verification-"+v.ID("local/cache", nil)+".bin")
}

func loadCycle(dir string, v *vault.Vault) (cycle, error) {
	state := cycle{Checked: make(map[string]bool)}
	path := ledgerFile(dir, v)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCycleLedgerSize {
		return state, errors.New("verification ledger is not a bounded regular file")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return state, err
	}
	defer root.Close()
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return state, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Size() > maxCycleLedgerSize || !os.SameFile(info, opened) {
		return state, errors.New("verification ledger changed while opening it")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxCycleLedgerSize+1))
	if len(b) > maxCycleLedgerSize {
		return state, errors.New("verification ledger exceeds its size limit")
	}
	if err != nil {
		return state, err
	}
	b, err = v.Open(ledgerDomain, b)
	if err != nil {
		return state, fmt.Errorf("invalid verification ledger: %w", err)
	}
	// Early builds compressed the whole JSON. Read these once and migrate on
	// the next successful checkpoint, without changing the repository format.
	legacyGzip := bytes.HasPrefix(b, []byte{0x1f, 0x8b})
	if legacyGzip {
		b, err = inflateCycle(b, maxExpandedCycleSize)
		if err != nil {
			return state, err
		}
	}
	var disk diskCycle
	if err := json.Unmarshal(b, &disk); err != nil {
		return state, err
	}
	state = disk.cycle
	if disk.CheckedGzip != nil {
		if legacyGzip || state.Checked != nil {
			return state, errors.New("ambiguous verification ledger encoding")
		}
		base, err := json.Marshal(state)
		if err != nil {
			return state, err
		}
		checked, err := inflateCycle(disk.CheckedGzip, maxExpandedCycleSize-len(base)+len("null"))
		if err != nil {
			return state, err
		}
		if err := json.Unmarshal(checked, &state.Checked); err != nil {
			return state, err
		}
	}
	if state.Checked == nil {
		state.Checked = make(map[string]bool)
	}
	return state, nil
}

func saveCycle(dir string, v *vault.Vault, state cycle) error {
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(b) > maxExpandedCycleSize {
		return errors.New("verification ledger exceeds expanded limit")
	}
	// Keep the original format whenever possible. Leave room for the vault
	// header, nonce and authentication tag on all supported ciphers.
	if len(b) > maxCycleLedgerSize-256 && len(state.Checked) != 0 {
		checked, err := json.Marshal(state.Checked)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		writer, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		if _, err = writer.Write(checked); err != nil {
			return err
		}
		if err = writer.Close(); err != nil {
			return err
		}
		state.Checked = nil
		b, err = json.Marshal(diskCycle{cycle: state, CheckedGzip: buf.Bytes()})
		if err != nil {
			return err
		}
	}
	b, err = v.Seal(ledgerDomain, b)
	if err != nil {
		return err
	}
	if len(b) > maxCycleLedgerSize {
		return errors.New("verification ledger cannot fit the 64 MiB rollback limit without losing history; previous ledger preserved")
	}
	return writeVerificationFile(dir, ledgerFile(dir, v), b)
}

func writeVerificationFile(dir, path string, b []byte) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".verify-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, path)
}

// Verify authenticates the complete metadata graph and a deterministic share
// of remaining packs. A full pass alone clears a repository-wide corruption latch.
func Verify(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, days int, full bool, workerLimit ...int) error {
	return verify(ctx, s, v, cacheDir, days, 0, full, nil, nil, nil, workerLimit...)
}

// VerifyWithProgress reports authenticated pack reads after metadata checks.
// The callback runs serially, outside repository worker goroutines.
func VerifyWithProgress(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, days int, full bool, progress func(done, total int), workerLimit ...int) error {
	return verify(ctx, s, v, cacheDir, days, 0, full, progress, nil, nil, workerLimit...)
}

// VerifyWithRestoreTest also exercises writing and re-reading local data.
// The callback receives a result for each latest host/job, even on repeat runs.
func VerifyWithRestoreTest(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, days int, full bool, progress func(done, total int), report func(RestoreTestResult), workers int) error {
	if report == nil {
		report = func(RestoreTestResult) {}
	}
	return verify(ctx, s, v, cacheDir, days, 0, full, progress, report, nil, workers)
}

// CheckSnapshots samples only the newly committed snapshots supplied by
// the local backup loop. It does not advance the scheduled verification cycle.
func CheckSnapshots(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, days int, targets map[string]bool, report func(RestoreTestResult), workers int) error {
	if len(targets) == 0 || report == nil {
		return errors.New("missing snapshot selection")
	}
	return verify(ctx, s, v, cacheDir, days, 0, false, nil, report, targets, workers)
}

// VerifyAtInterval budgets rolling pack reads across the remaining scheduled
// visits. A nil report disables only the additional local restore sample.
func VerifyAtInterval(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, days int, interval time.Duration, full bool, progress func(done, total int), report func(RestoreTestResult), workers int) error {
	return verify(ctx, s, v, cacheDir, days, interval, full, progress, report, nil, workers)
}

// A rolling check runs at most once per UTC day. Count today's visit and
// only the visits that will still fit before the deadline. After completion
// the next deadline is relative to that completion, not the next visit.
func verificationVisits(state cycle, now time.Time, interval time.Duration) int {
	const day = 24 * time.Hour
	start := state.Start.UTC().Truncate(day)
	if !state.LastComplete.IsZero() {
		start = state.LastComplete.UTC().Truncate(day).Add(day)
	}
	today := now.UTC().Truncate(day)
	if start.After(today) {
		return 1 // The local clock moved backwards. Do not extend the budget.
	}
	remainingDays := state.Days - int(today.Sub(start)/day)
	stride := max(1, int((interval+day-1)/day))
	return 1 + max(0, remainingDays-1)/stride
}

func verify(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, days int, interval time.Duration, full bool, progress func(done, total int), test func(RestoreTestResult), targets map[string]bool, workerLimit ...int) (err error) {
	return verifyReview(ctx, s, v, cacheDir, days, interval, full, progress, test, targets, nil, workerLimit...)
}

func verifyReview(ctx context.Context, s store.Store, v *vault.Vault, cacheDir string, days int, interval time.Duration, full bool, progress func(done, total int), test func(RestoreTestResult), targets map[string]bool, review *review, workerLimit ...int) (err error) {
	workers := parallel.DefaultWorkers
	if len(workerLimit) > 0 {
		workers = workerLimit[0]
	}
	if days < 1 || days > 36500 {
		return errors.New("verification cycle must be between 1 and 36500 days")
	}
	bad, err := latched(ctx, s)
	if err != nil {
		return err
	}
	if review != nil && (!bad || store.IsReadOnly(s)) {
		return errors.New("reconciliation requires a recorded incident and the primary repository")
	}
	if bad && full && test == nil {
		test = func(RestoreTestResult) {}
	}
	if bad && !full {
		return errors.New("integrity failure recorded; repair the repository and run verify --full")
	}
	now := time.Now().UTC()
	if !full && cacheDir != "" {
		if metadata, ok := newVerificationStore(s, v, cacheDir, days, now); ok {
			s = metadata
			defer func() {
				if err == nil {
					metadata.save(cacheDir, v)
				}
			}()
		}
	}
	fail := func(cause error) error {
		if review != nil {
			return cause
		}
		return failIntegrity(ctx, s, v, cause)
	}
	c, err := loadCatalog(ctx, s, v, workers, true)
	if err != nil {
		return fail(err)
	}
	committed := make(map[string]bool)
	samples := make(map[sampleKey]sample)
	if err := verifyCommitted(ctx, s, v, c, workers, committed, samples, test != nil, targets, now.Unix()/86400); err != nil {
		return fail(err)
	}
	_, retiring, err := detached(ctx, s, v, c, committed, workers, nil)
	if err != nil {
		return fail(err)
	}
	state, err := loadCycle(cacheDir, v)
	if err != nil && (!full || review != nil) {
		return err
	}
	witnesses, err := checkHistory(ctx, s, v, state.Committed, committed, retiring, full, workers, review)
	if err != nil {
		return fail(err)
	}
	if review != nil {
		if review.confirm == "" {
			return nil
		}
		usable := false
		for _, p := range samples {
			if !p.result.Skipped {
				usable = true
			}
		}
		if !usable {
			return errors.New("cannot reconcile without a restorable sample")
		}
	}
	// A full check can share authenticated pack reads with its own samples.
	// Never carry them across runs or reuse them during incident recovery.
	var sampled map[string]bool
	if full && test != nil && !bad && review == nil {
		sampled = make(map[string]bool)
	}
	if test != nil {
		if err := testRestoreSamples(ctx, s, v, cacheDir, c, workers, samples, sampled, test); err != nil {
			return fmt.Errorf("restore test: %w", err)
		}
	}
	if targets != nil {
		return nil
	}
	state.Committed = committed
	state.Days = days
	today := now.Format(time.DateOnly)
	if state.Start.IsZero() || full {
		state.Start = now
		state.Checked = make(map[string]bool)
	}
	if state.LastRun == today && !full {
		if err := saveCycle(cacheDir, v, state); err != nil {
			return err
		}
		if progress != nil {
			progress(0, 0)
		}
		return nil
	}
	pending := make([]string, 0, len(c.packs))
	for _, id := range c.packs {
		if !state.Checked[id] || full {
			pending = append(pending, id)
		}
	}
	visits := 1
	if !full {
		visits = verificationVisits(state, now, interval)
	}
	quota := (len(pending) + visits - 1) / visits
	var ledgerErr error
	err = parallel.Each(ctx, workers, quota, func(ctx context.Context, i int) (string, error) {
		id := pending[i]
		if sampled[id] {
			return id, ctx.Err()
		}
		_, err := c.readPack(ctx, s, v, id)
		return id, err
	}, func(i int, id string) error {
		state.Checked[id] = true
		if progress != nil && i+1 < quota {
			progress(i+1, quota)
		}
		if review == nil && (i+1)%max(64, (quota+63)/64) == 0 {
			ledgerErr = saveCycle(cacheDir, v, state)
			return ledgerErr
		}
		return nil
	})
	if err != nil {
		if ledgerErr != nil {
			return ledgerErr
		}
		if review != nil {
			return err
		}
		saveErr := saveCycle(cacheDir, v, state)
		return errors.Join(failIntegrity(ctx, s, v, err), saveErr)
	}
	if review != nil {
		if err := review.record(ctx, s, v); err != nil {
			return err
		}
	}
	state.LastRun = today
	if quota == len(pending) {
		state.LastComplete = now
		state.Start = time.Time{}
		state.Checked = make(map[string]bool)
	}
	if err := saveCycle(cacheDir, v, state); err != nil {
		return err
	}
	if full && bad {
		for _, id := range witnesses {
			if err := s.Delete(ctx, missingPrefix+id); err != nil {
				return err
			}
		}
		if err := s.Delete(ctx, healthKey); err != nil {
			return err
		}
	}
	if progress != nil {
		progress(quota, quota)
	}
	return nil
}

type VerificationStatus struct {
	LastComplete time.Time
	Failed       bool
	Overdue      bool
	CheckedPacks int
}

func ReadVerificationStatus(ctx context.Context, s store.Store, v *vault.Vault, dir string) (VerificationStatus, error) {
	state, err := loadCycle(dir, v)
	if err != nil {
		return VerificationStatus{}, err
	}
	bad, err := latched(ctx, s)
	if err != nil {
		return VerificationStatus{}, err
	}
	start := state.LastComplete
	if start.IsZero() {
		start = state.Start
	}
	overdue := state.Days > 0 && !start.IsZero() && time.Now().UTC().After(start.AddDate(0, 0, state.Days))
	return VerificationStatus{LastComplete: state.LastComplete, Failed: bad, Overdue: overdue, CheckedPacks: len(state.Checked)}, nil
}

func Status(ctx context.Context, s store.Store, v *vault.Vault, dir string, w io.Writer, workerLimit ...int) error {
	workers := parallel.DefaultWorkers
	if len(workerLimit) > 0 {
		workers = workerLimit[0]
	}
	state, err := ReadVerificationStatus(ctx, s, v, dir)
	if err != nil {
		return err
	}
	last := "never"
	if !state.LastComplete.IsZero() {
		last = state.LastComplete.Format(time.RFC3339)
	}
	if _, err := fmt.Fprintf(w, "last_complete_verification=%s integrity_failure=%t cycle_overdue=%t cycle_verified_packs=%d\n", last, state.Failed, state.Overdue, state.CheckedPacks); err != nil {
		return err
	}
	points, err := statusHeaders(ctx, s, v, dir, workers)
	if errors.Is(err, store.ErrNotFound) {
		// Prune may have removed a marker or manifest after LIST. Take one
		// fresh inventory. A still-committed missing object remains an error.
		points, err = statusHeaders(ctx, s, v, dir, workers)
	}
	if err != nil {
		return err
	}
	latest := make(map[string]model.Snapshot)
	for _, snap := range points {
		key := snap.Host + "/" + snap.Job
		if snap.Created.After(latest[key].Created) {
			latest[key] = snap
		}
	}
	for _, k := range sortedKeys(latest) {
		snap := latest[k]
		if _, err := fmt.Fprintf(w, "source=%s latest=%s snapshot=%s\n", k, snap.Created.Format(time.RFC3339), snap.ID); err != nil {
			return err
		}
	}
	if state.Failed {
		return errors.New("integrity failure recorded")
	}
	if state.Overdue {
		return errors.New("verification cycle overdue")
	}
	return nil
}
