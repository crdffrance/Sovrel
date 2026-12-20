package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"sovrel.local/sovrel/internal/store"
)

func TestTransferRetry(t *testing.T) {
	ctx := t.Context()
	var reconnects atomic.Int32
	tr := &transferStore{reconnect: func(context.Context) (store.Store, func(), error) {
		reconnects.Add(1)
		return nil, nil, nil
	}}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			err := tr.retry(ctx, func(store.Store) error {
				if reconnects.Load() == 0 {
					return syscall.ECONNRESET
				}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if reconnects.Load() != 1 {
		t.Fatal("duplicate reconnects", reconnects.Load())
	}
	for _, fail := range []error{os.ErrPermission, store.ErrExists, context.Canceled, errors.New("invalid MAC")} {
		if err := tr.retry(ctx, func(store.Store) error { return fail }); err != fail || reconnects.Load() != 1 {
			t.Fatal(err)
		}
	}
	stop := errors.New("owner changed")
	tr.reconnect = func(context.Context) (store.Store, func(), error) { return nil, nil, stop }
	if err := tr.retry(ctx, func(store.Store) error { return syscall.ECONNRESET }); !errors.Is(err, stop) {
		t.Fatal(err)
	}

	if err := tr.retry(ctx, func(store.Store) error { t.Fatal("used disconnected store after losing lock"); return nil }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
}

type lostReply struct{ store.Store }

func (r lostReply) PutNew(ctx context.Context, key string, b []byte) error {
	if err := r.Store.PutNew(ctx, key, b); err != nil {
		return err
	}
	return syscall.ECONNRESET
}

func TestTransferLostReply(t *testing.T) {
	ctx := t.Context()
	s, err := store.New(ctx, store.Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(io.Closer).Close()
	tr := &transferStore{current: lostReply{s}, reconnect: func(context.Context) (store.Store, func(), error) { return s, nil, nil }}
	if err := tr.PutNew(ctx, "commits/test", []byte("original")); !errors.Is(err, store.ErrExists) {
		t.Fatal(err)
	}
	if b, err := tr.Get(ctx, "commits/test"); err != nil || string(b) != "original" {
		t.Fatal(err, string(b))
	}
	if keys, err := tr.List(ctx, "commits/"); err != nil || len(keys) != 1 {
		t.Fatal(err, keys)
	}
}

func TestTransferStoreRepairPolicy(t *testing.T) {
	plain, err := store.New(t.Context(), store.Config{LocalPath: filepath.Join(t.TempDir(), "repo")})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.(io.Closer).Close()
	if newTransferStore(plain, Config{}, nil, nil, nil).RequiresReplicaRepair() {
		t.Fatal("single destination cannot defer indexes")
	}
	if !newTransferStore(&store.Replica{}, Config{}, nil, nil, nil).RequiresReplicaRepair() {
		t.Fatal("replica repair was disabled")
	}
}
