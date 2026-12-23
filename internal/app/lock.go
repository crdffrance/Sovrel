package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const lockKey = "control/lock-v1"
const lockDomain = "control/lock-v1"

var ErrRepositoryBusy = errors.New("repository locked")

type lockInfo struct {
	Token   string
	Host    string
	Command string
	Since   time.Time
}

type repositoryLock struct {
	cas        store.CASStore
	repository store.Config
	vault      *vault.Vault
	busy, free []byte
}

func lockBlob(v *vault.Vault, l lockInfo) ([]byte, error) {
	data, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return v.Seal(lockDomain, data)
}
func readLock(ctx context.Context, s store.Store, v *vault.Vault) (lockInfo, []byte, error) {
	var l lockInfo
	b, err := s.Get(ctx, lockKey)
	if err != nil {
		return l, nil, err
	}
	p, err := v.Open(lockDomain, b)
	if err != nil {
		return l, nil, err
	}
	err = json.Unmarshal(p, &l)
	return l, b, err
}

func acquire(ctx context.Context, s store.Store, v *vault.Vault, host, command string, repository store.Config) (*repositoryLock, error) {
	return acquireWithRecovery(ctx, s, v, host, command, repository, "")
}

// Only a completed operation may create a pending release. Bind the proof
// to the exact authenticated owner bytes. Never infer ownership from age,
// process ID, host name or an unsigned local token.
func pendingReleasePath(dir string, v *vault.Vault) string {
	return filepath.Join(dir, "release-"+v.ID("local/lock-path-v1", nil))
}

func rememberRelease(dir string, v *vault.Vault, busy []byte) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return saveAgentRecord(dir, pendingReleasePath(dir, v), []byte(v.ID("local/finished-lock-v1", busy)))
}

func finishedOwner(dir string, v *vault.Vault, raw []byte) bool {
	if dir == "" {
		return false
	}
	name := pendingReleasePath(dir, v)
	st, err := os.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || st.Size() != 64 {
		return false
	}
	data, err := os.ReadFile(name)
	return err == nil && string(data) == v.ID("local/finished-lock-v1", raw)
}

func acquireWithRecovery(ctx context.Context, s store.Store, v *vault.Vault, host, command string, repository store.Config, cache string) (*repositoryLock, error) {
	cas, ok := s.(store.CASStore)
	if !ok {
		return nil, errors.New("backend does not support conditional repository locking")
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	owner := lockInfo{Token: hex.EncodeToString(token[:]), Host: host, Command: command, Since: time.Now().UTC()}
	busy, err := lockBlob(v, owner)
	if err != nil {
		return nil, err
	}
	free, err := lockBlob(v, lockInfo{})
	if err != nil {
		return nil, err
	}
	prev, raw, err := readLock(ctx, s, v)
	switch {
	case errors.Is(err, store.ErrNotFound):
		err = s.PutNew(ctx, lockKey, busy)
	case err != nil:
		return nil, err
	case prev.Token != "" && !finishedOwner(cache, v, raw):
		return nil, fmt.Errorf("%w by %s on %s since %s (token %s)", ErrRepositoryBusy, prev.Command, prev.Host, prev.Since.Format(time.RFC3339), prev.Token)
	default:
		err = cas.Replace(ctx, lockKey, raw, busy)
	}
	if err != nil {
		if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrExists) {
			return nil, fmt.Errorf("%w: another operation acquired the lock concurrently", ErrRepositoryBusy)
		}
		if repository.LocalPath == "" && store.Transient(err) {
			// A lost reply can leave the attempted lock installed remotely.
			if cleanup := releaseRemoteLock(repository, v, busy, free); cleanup != nil {
				err = errors.Join(err, cleanup, rememberRelease(cache, v, busy))
			}
		}
		return nil, fmt.Errorf("acquire repository lock: %w", err)
	}
	if cache != "" && (prev.Token != "" || repository.LocalPath == "") {
		_ = os.Remove(pendingReleasePath(cache, v))
	}
	return &repositoryLock{cas: cas, repository: repository, vault: v, busy: busy, free: free}, nil
}

// Operation workers are joined before this point. Persist evidence before
// the network call so losing the process or its reply during release does
// not strand the next run. Local releases need no network round trip.
// Keep the receipt until the next successful acquisition: deleting after
// CAS could remove a newer owner's receipt.
func (l *repositoryLock) releaseFinished(cache string) error {
	if cache != "" && l.repository.LocalPath == "" {
		// A local write failure must never prevent attempting the real release.
		// The caller retries the receipt if the remote release also fails.
		_ = rememberRelease(cache, l.vault, l.busy)
	}
	return l.release()
}

func (l *repositoryLock) release() error {
	clean, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := l.cas.Replace(clean, lockKey, l.busy, l.free)
	cancel()
	if err != nil && (l.repository.SMB != nil || (l.repository.LocalPath == "" && store.Transient(err))) && !errors.Is(err, store.ErrConflict) {
		if reconnectErr := releaseRemoteLock(l.repository, l.vault, l.busy, l.free); reconnectErr != nil {
			return errors.Join(err, fmt.Errorf("reconnect to release repository lock: %w", reconnectErr))
		}
		return nil
	}
	return err
}

func (l *repositoryLock) useReconnectedStore(ctx context.Context, s store.Store) error {
	if err := vault.Validate(ctx, s, l.vault); err != nil {
		return err
	}
	current, err := s.Get(ctx, lockKey)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, l.busy) {
		return errors.New("repository lock changed while disconnected")
	}
	cas, ok := s.(store.CASStore)
	if !ok {
		return errors.New("backend does not support conditional repository locking")
	}
	l.cas = cas
	return nil
}

func releaseRemoteLock(repository store.Config, v *vault.Vault, busy, free []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := store.OpenExisting(ctx, repository)
	if err != nil {
		return err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	if err := vault.Validate(ctx, s, v); err != nil {
		return err
	}
	current, err := s.Get(ctx, lockKey)
	if err != nil || bytes.Equal(current, free) {
		return err // The server may have applied the release before the disconnect.
	}
	cas, ok := s.(store.CASStore)
	if !ok {
		return errors.New("backend does not support conditional repository locking")
	}
	return cas.Replace(ctx, lockKey, busy, free)
}

func unlock(ctx context.Context, s store.Store, v *vault.Vault, token string) error {
	current, raw, err := readLock(ctx, s, v)
	if err != nil {
		return err
	}
	if current.Token == "" || token == "" || current.Token != token {
		return errors.New("no matching lock: supply the exact owner token after stopping its process")
	}
	free, err := lockBlob(v, lockInfo{})
	if err != nil {
		return err
	}
	cas, ok := s.(store.CASStore)
	if !ok {
		return errors.New("conditional lock unavailable")
	}
	return cas.Replace(ctx, lockKey, raw, free)
}

// Keep the scheduler's busy/defer behavior without suggesting a remote unlock.
type localBackupBusy struct{ cause error }

func (e localBackupBusy) Error() string        { return e.cause.Error() }
func (e localBackupBusy) Unwrap() error        { return e.cause }
func (e localBackupBusy) Is(target error) bool { return target == ErrRepositoryBusy }

// Reserve the local writer before indexing, editing path selections or
// touching the remote lock. The kernel releases this lock on process exit.
// The remote CAS lock remains mandatory for writers on other machines.
func reserveBackup(ctx context.Context, dir string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := openOperationLock(dir, "backup-writer.lock", 0600)
	if err != nil {
		return nil, err
	}
	if err = filelock.Lock(f); err != nil {
		f.Close()
		if errors.Is(err, filelock.ErrBusy) {
			return nil, localBackupBusy{errors.New("another local backup is already using this cache. No second backup started. Check sovrel agent status or the running CLI")}
		}
		return nil, err
	}
	// An agent started before the upgrade does not hold backup-writer.lock.
	// Require its live OS lock as well as state, never a stale PID alone.
	if !isScheduledTask(ctx) {
		live, err := daemonRunning(dir)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("check local backup agent: %w", err)
		}
		if live {
			state, err := readDaemonState(dir)
			if err != nil {
				f.Close()
				return nil, fmt.Errorf("check active backup before indexing: %w", err)
			}
			if state.PID > 0 && state.Running == "backup" {
				f.Close()
				return nil, localBackupBusy{fmt.Errorf("the agent is already backing up this plan (PID %d). No second backup started. Check sovrel agent status", state.PID)}
			}
		}
	}
	return f, nil
}
