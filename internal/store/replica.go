package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"sovrel.local/sovrel/internal/parallel"
)

// Replica writes immutable repository objects to a second store before their
// primary publication is considered complete. Reads, locks and deletions use
// only the primary; the replica's credentials never need DeleteObject.
type Replica struct {
	primary CASStore
	copy    Store
}

const replicaReadyKey = "replica/ready-v1"

func NewReplica(primary CASStore, copy Store) *Replica {
	return &Replica{primary: primary, copy: copy}
}

func replicatedKey(key string) bool {
	if key == "repo/recovery-v1" || key == "repo/phrase-recovery-v1" {
		return true
	}
	for _, prefix := range []string{"packs/", "indexes/", "pages/", "snapshots/", "commits/", "expired/", "retiring/"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func copyExact(ctx context.Context, destination Store, key string, data []byte) error {
	err := destination.PutNew(ctx, key, data)
	if err != nil && !errors.Is(err, ErrExists) {
		return fmt.Errorf("replicate %s: %w", key, err)
	}
	actual, err := destination.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("read back replica %s: %w", key, err)
	}
	if !bytes.Equal(actual, data) {
		return fmt.Errorf("replica object differs from primary: %s", key)
	}
	return nil
}

// During a repeated sync, avoid sending a full PUT for every known S3
// object. Listings are only hints. Compare every byte, and fall back to
// conditional creation if an object disappeared since the listing. Locked
// copies always use PutNew so retention is confirmed by the service.
func syncExact(ctx context.Context, destination Store, key string, data []byte, listed bool) error {
	if listed {
		actual, err := destination.Get(ctx, key)
		if err == nil {
			if !bytes.Equal(actual, data) {
				return fmt.Errorf("replica object differs from primary: %s", key)
			}
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("read existing replica %s: %w", key, err)
		}
	}
	return copyExact(ctx, destination, key, data)
}

func (r *Replica) Get(ctx context.Context, key string) ([]byte, error) {
	return r.primary.Get(ctx, key)
}
func (r *Replica) List(ctx context.Context, prefix string) ([]string, error) {
	return r.primary.List(ctx, prefix)
}
func (r *Replica) Delete(ctx context.Context, key string) error {
	return r.primary.Delete(ctx, key)
}
func (r *Replica) Replace(ctx context.Context, key string, old, next []byte) error {
	return r.primary.Replace(ctx, key, old, next)
}
func (r *Replica) PutNew(ctx context.Context, key string, data []byte) error {
	if strings.HasPrefix(key, "commits/") {
		// A commit is the publication boundary. Never expose it on the primary
		// until the destination has accepted and read back its copy.
		existing, err := r.primary.Get(ctx, key)
		if err == nil {
			if err := copyExact(ctx, r.copy, key, existing); err != nil {
				return err
			}
			return ErrExists
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := copyExact(ctx, r.copy, key, data); err != nil {
			return err
		}
		return r.primary.PutNew(ctx, key, data)
	}
	err := r.primary.PutNew(ctx, key, data)
	if !replicatedKey(key) || (err != nil && !errors.Is(err, ErrExists)) {
		return err
	}
	if errors.Is(err, ErrExists) {
		data, err = r.primary.Get(ctx, key)
		if err != nil {
			return err
		}
	}
	if copyErr := copyExact(ctx, r.copy, key, data); copyErr != nil {
		return copyErr
	}
	return err
}

// Ensure replays an interrupted primary write to the replica before an orphan
// pack can be added to the deduplication cache and reused by a new snapshot.
func (r *Replica) Ensure(ctx context.Context, key string) error {
	if !replicatedKey(key) {
		return fmt.Errorf("cannot replicate mutable object %q", key)
	}
	data, err := r.primary.Get(ctx, key)
	if err != nil {
		return err
	}
	return copyExact(ctx, r.copy, key, data)
}

func (r *Replica) readyKey() string {
	if s, ok := r.copy.(*s3Store); ok && s.mode != "" {
		return fmt.Sprintf("replica/ready-v1-%s-%d", s.mode, s.days)
	}
	return replicaReadyKey
}

func (r *Replica) Ready(ctx context.Context) error {
	header, err := r.primary.Get(ctx, "repo/recovery-v1")
	if err != nil {
		return err
	}
	copyHeader, err := r.copy.Get(ctx, "repo/recovery-v1")
	if err != nil || !bytes.Equal(copyHeader, header) {
		return errors.New("replica header differs from primary; run sovrel replica sync")
	}
	want := sha256.Sum256(header)
	marker, err := r.copy.Get(ctx, r.readyKey())
	if err != nil || !bytes.Equal(marker, want[:]) {
		return errors.New("replica has not been synchronized; run sovrel replica sync")
	}
	return nil
}

// Sync copies the current repository to a new append-only replica. Commit
// markers are copied last, after every referenced data class. A concurrent
// primary mutation must be excluded by the caller's repository lock.
func (r *Replica) Sync(ctx context.Context, workers int) (int, error) {
	count := 0
	for _, prefix := range []string{"repo/", "packs/", "indexes/", "pages/", "snapshots/", "expired/", "retiring/", "commits/"} {
		keys, err := r.primary.List(ctx, prefix)
		if err != nil {
			return count, err
		}
		if prefix == "repo/" {
			for _, key := range keys {
				if key != "repo/recovery-v1" && key != "repo/phrase-recovery-v1" {
					return count, fmt.Errorf("unexpected repository header %q", key)
				}
			}
		}
		var listed map[string]ObjectVersion
		if target, ok := r.copy.(*s3Store); ok && target.mode == "" && len(keys) >= 4 {
			// Some write-only service policies lack ListBucket. Keep the
			// original authenticated copy path in that case.
			if versions, e := target.ListVersions(ctx, prefix); e == nil {
				listed = versions
			}
		}
		limit := workers
		if prefix == "snapshots/" || prefix == "pages/" {
			limit = 1 // a v1 manifest can be hundreds of MiB
		}
		err = parallel.Each(ctx, limit, len(keys), func(ctx context.Context, i int) (string, error) {
			key := keys[i]
			if !replicatedKey(key) {
				return "", fmt.Errorf("unexpected repository object %q", key)
			}
			data, err := r.primary.Get(ctx, key)
			if err != nil {
				return "", fmt.Errorf("read primary %s: %w", key, err)
			}
			_, exists := listed[key]
			return key, syncExact(ctx, r.copy, key, data, exists)
		}, func(_ int, _ string) error {
			count++
			return nil
		})
		if err != nil {
			return count, err
		}
	}
	header, err := r.primary.Get(ctx, "repo/recovery-v1")
	if err != nil {
		return count, err
	}
	ready := sha256.Sum256(header)
	if err := copyExact(ctx, r.copy, r.readyKey(), ready[:]); err != nil {
		return count, err
	}
	return count, nil
}
