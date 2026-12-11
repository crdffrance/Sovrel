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
	"time"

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
	case prev.Token != "":
		return nil, fmt.Errorf("%w by %s on %s since %s (token %s)", ErrRepositoryBusy, prev.Command, prev.Host, prev.Since.Format(time.RFC3339), prev.Token)
	default:
		err = cas.Replace(ctx, lockKey, raw, busy)
	}
	if err != nil {
		if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrExists) {
			return nil, fmt.Errorf("%w: another operation acquired the lock concurrently", ErrRepositoryBusy)
		}
		if repository.SMB != nil && store.IsSMBConnectionError(err) {
			// A lost reply can leave the attempted lock installed remotely.
			err = errors.Join(err, releaseSMBLock(repository, v, busy, free))
		}
		return nil, fmt.Errorf("acquire repository lock: %w", err)
	}
	return &repositoryLock{cas: cas, repository: repository, vault: v, busy: busy, free: free}, nil
}

func (l *repositoryLock) release() error {
	clean, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := l.cas.Replace(clean, lockKey, l.busy, l.free)
	cancel()
	if err != nil && l.repository.SMB != nil && !errors.Is(err, store.ErrConflict) {
		if reconnectErr := releaseSMBLock(l.repository, l.vault, l.busy, l.free); reconnectErr != nil {
			return errors.Join(err, fmt.Errorf("reconnect to release SMB lock: %w", reconnectErr))
		}
		return nil
	}
	return err
}

func (l *repositoryLock) reconnectSMB(ctx context.Context) (store.Store, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	s, err := store.OpenExisting(ctx, l.repository)
	if err != nil {
		return nil, err
	}
	if err := l.useReconnectedStore(ctx, s); err != nil {
		if closer, ok := s.(io.Closer); ok {
			closer.Close()
		}
		return nil, err
	}
	return s, nil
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
		return errors.New("repository lock changed while SMB was disconnected")
	}
	cas, ok := s.(store.CASStore)
	if !ok {
		return errors.New("backend does not support conditional repository locking")
	}
	l.cas = cas
	return nil
}

func releaseSMBLock(repository store.Config, v *vault.Vault, busy, free []byte) error {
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
