package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

var errTransferAborted = errors.New("transfer session could not be revalidated")

// Retry immutable reads and conditional creates, never lease mutations.
// Concurrent workers that lose the same session share one reconnect.
type transferStore struct {
	window       *networkWindow
	pace         transferPacer
	mu           sync.RWMutex
	current      store.Store
	generation   int
	aborted      error
	closeCurrent func()
	reconnect    func(context.Context) (store.Store, func(), error)
	journal      *runLog
	delay        time.Duration
}

func newTransferStore(s store.Store, c Config, lock *repositoryLock, v *vault.Vault, journal *runLog) *transferStore {
	t := &transferStore{pace: transferPacer{rate: int64(c.RateMiB) << 20}, current: s, delay: time.Second, journal: journal}
	t.pace.hours, _ = parseRateHours(c.RateHours)
	if c.Adaptive {
		t.window = newNetworkWindow()
	}
	t.reconnect = func(ctx context.Context) (store.Store, func(), error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if lock == nil {
			next, closeNext, err := openDesktopStore(ctx, c.Repository, true)
			if err != nil {
				return nil, nil, err
			}
			if err := vault.Validate(ctx, next, v); err != nil {
				closeNext()
				return nil, nil, err
			}
			return next, closeNext, nil
		}
		primary, err := store.OpenExisting(ctx, c.Repository)
		if err != nil {
			return nil, nil, err
		}
		closePrimary := func() {
			if closer, ok := primary.(io.Closer); ok {
				_ = closer.Close()
			}
		}
		next := primary
		cleanup := closePrimary
		if _, mirrored := s.(*store.Replica); mirrored {
			copyStore, closeCopy, err := openReplica(ctx, primary, c.Replica)
			if err != nil {
				closePrimary()
				return nil, nil, err
			}
			cleanup = func() { closeCopy(); closePrimary() }
			if err := copyStore.Ready(ctx); err != nil {
				cleanup()
				return nil, nil, err
			}
			next = copyStore
		}
		if err := lock.useReconnectedStore(ctx, next); err != nil {
			cleanup()
			return nil, nil, err
		}
		return next, cleanup, nil
	}
	return t
}

func (t *transferStore) ReadOnly() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return store.IsReadOnly(t.current)
}

func (t *transferStore) close() {
	if t.closeCurrent != nil {
		t.closeCurrent()
	}
}

func (t *transferStore) refresh(ctx context.Context, generation int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.aborted != nil {
		return t.aborted
	}
	if generation != t.generation {
		return nil
	}
	next, cleanup, err := t.reconnect(ctx)
	if err != nil && !store.Transient(err) && ctx.Err() == nil {
		t.aborted = errors.Join(errTransferAborted, err)
		return t.aborted
	}
	if err != nil {
		return err
	}
	t.close()
	t.current, t.closeCurrent = next, cleanup
	t.generation++
	return nil
}

func (t *transferStore) retry(ctx context.Context, action func(store.Store) error) error {
	return t.retryAttempt(ctx, false, action)
}

func (t *transferStore) retryAttempt(ctx context.Context, pack bool, action func(store.Store) error) error {
	perform := func() (int, error) {
		if err := t.window.acquireAttempt(ctx, pack); err != nil {
			return 0, err
		}
		t.mu.RLock()
		generation, err := t.generation, t.aborted
		if err == nil {
			err = action(t.current)
		}
		t.mu.RUnlock()
		t.window.finishAttempt(err, pack)
		return generation, err
	}
	generation, err := perform()
	for attempt := 0; attempt < 6 && store.Transient(err); attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := t.delay << attempt
		if t.journal != nil {
			t.journal.warn("Connection interrupted. Reconnecting and retrying the affected transfer in %s (attempt %d/6).", delay, attempt+1)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if err = t.refresh(ctx, generation); err != nil {
			if !store.Transient(err) {
				return err
			}
			continue
		}
		generation, err = perform()
	}
	return err
}
func (t *transferStore) Get(ctx context.Context, key string) (data []byte, err error) {
	var attempt store.ReadAttempt
	retried := false
	err = t.retry(ctx, func(s store.Store) error {
		var e error
		started := time.Now()
		data, e = attempt.Get(ctx, s, key)
		if e != nil {
			retried = true
		} else if !retried {
			if t.window != nil && t.window.s3 && strings.HasPrefix(key, "indexes/") {
				t.window.sampleIndex(len(data), time.Since(started))
			} else {
				t.window.sample(false, len(data), time.Since(started))
			}
		}
		return e
	})
	if err == nil {
		err = t.pace.wait(ctx, len(data))
	}
	return
}
func (t *transferStore) List(ctx context.Context, prefix string) (keys []string, err error) {
	err = t.retry(ctx, func(s store.Store) error {
		var e error
		keys, e = s.List(ctx, prefix)
		return e
	})
	return
}

// A high RTT alone is not evidence of a shared bandwidth bottleneck.
// Keep the full window on distant, fast stores until a large upload
// actually took roughly a second or longer.
func (t *transferStore) staggerPack(key string, size int) bool {
	w := t.window
	if size < 4<<20 || !strings.HasPrefix(key, "packs/") || w == nil || !w.s3 || t.pace.rate > 0 {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	s, ok := t.current.(interface{ HighLatencyS3() bool })
	if !ok || t.aborted != nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	measured := false
	for _, sample := range w.up[4:] { // 4–8 MiB and 8 MiB or more
		if sample.baseline > 0 {
			measured = true
			if sample.baseline <= 8<<20 {
				return true
			}
		}
	}
	return !measured && !s.HighLatencyS3()
}

func (t *transferStore) PutNew(ctx context.Context, key string, data []byte) error {
	pack := t.staggerPack(key, len(data))
	retried := false
	return t.retryAttempt(ctx, pack, func(s store.Store) error {
		if err := t.pace.wait(ctx, len(data)); err != nil {
			return err
		}
		started := time.Now()
		err := s.PutNew(ctx, key, data)
		if err != nil {
			retried = true
		} else if !retried {
			elapsed := time.Since(started)
			t.window.sample(true, len(data), elapsed)
			if len(data) < 256<<10 && strings.HasPrefix(key, "packs/") && t.pace.rate == 0 && isDistantS3(s) {
				t.window.smallPayload(len(data), elapsed)
			}
		}
		return err
	})
}

// Only a directly connected, healthy S3 backup can stage extra pages.
// Never unwrap a replica or bypass the configured network window.
func (t *transferStore) S3PageWindow() int {
	w := t.window
	if w == nil || !w.s3 || t.pace.rate > 0 {
		return 1
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	backend, ok := t.current.(interface{ HighLatencyS3() bool })
	if !ok || t.aborted != nil {
		return 1
	}
	distant := backend.HighLatencyS3()
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Now().Before(w.holdUntil) {
		return 1
	}
	// On a short link, one page of overlap is sufficient for sparse writes.
	if !distant {
		return min(2, w.limit)
	}
	return w.limit
}

// PreferPageRead is never forwarded through a mirror. Reconnection
// validates and reinstates the original topology before resuming I/O.
func (t *transferStore) PreferPageRead() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	hint, ok := t.current.(interface{ PreferPageRead() bool })
	return ok && t.aborted == nil && hint.PreferPageRead()
}

// RequiresReplicaRepair distinguishes a real mirror from the no-op Ensure
// on a single destination. Reconnection preserves this topology.
func (t *transferStore) RequiresReplicaRepair() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, mirrored := t.current.(*store.Replica)
	return mirrored
}

func (t *transferStore) Ensure(ctx context.Context, key string) error {
	return t.retry(ctx, func(s store.Store) error {
		if mirror, ok := s.(*store.Replica); ok {
			return mirror.Ensure(ctx, key)
		}
		return nil
	})
}
func (t *transferStore) Delete(context.Context, string) error {
	return errors.New("deletion is unavailable during a transfer")
}

func checkDestinationSpace(ctx context.Context, s store.Store) error {
	if checker, ok := s.(interface {
		CheckSpace(context.Context, uint64) error
	}); ok {
		if err := checker.CheckSpace(ctx, 1<<20); err != nil {
			return fmt.Errorf("backup destination: %w", err)
		}
	}
	return nil
}

func (t *transferStore) StableManifestPages() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	backend, ok := t.current.(interface{ StableManifestPages() bool })
	return ok && t.aborted == nil && backend.StableManifestPages()
}

// S3ShortPacks is a hint for the next new data pack only. A transient
// failure on a distant link can otherwise cost a whole large retransmit.
// Never change chunk boundaries, a user's rate limit, or mirrored stores.
func (t *transferStore) S3ShortPacks() bool {
	w := t.window
	if w == nil || !w.s3 || t.pace.rate > 0 {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	s, ok := t.current.(interface{ HighLatencyS3() bool })
	if !ok || t.aborted != nil || !s.HighLatencyS3() {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Now().Before(w.holdUntil) {
		return true
	}
	// Two MiB/s per request makes a full pack take at least four seconds.
	// Include both pack sizes to let a recovered link promote itself.
	for _, sample := range w.up[4:] {
		if sample.samples >= 4 && sample.baseline >= 2<<20 {
			return false
		}
	}
	for _, sample := range w.up[4:] {
		if sample.samples >= 4 && sample.baseline > 0 {
			return true
		}
	}
	return false
}

// S3Pipeline is restricted to direct, windowed stores. Each network request
// from either stage still has to take a slot and honor reconnect backoff.
func (t *transferStore) S3Pipeline() bool {
	w := t.window
	if w == nil || !w.s3 || t.pace.rate > 0 {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	s, ok := t.current.(interface{ HighLatencyS3() bool })
	if !ok || t.aborted != nil || !s.HighLatencyS3() {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.limit >= 2 && !time.Now().Before(w.holdUntil)
}

func isDistantS3(s store.Store) bool {
	hint, ok := s.(interface{ HighLatencyS3() bool })
	return ok && hint.HighLatencyS3()
}
