package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
	"testing"
	"time"
)

func TestWindowsReplaceWithReader(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	l := &localStore{root: r}
	const key = "control/lock-v1"
	ctx := t.Context()
	old, next := []byte("before"), []byte("after")
	if err := l.PutNew(ctx, key, old); err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(filepath.Join(r.Name(), key))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), key)
	defer f.Close()
	short, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	if err := l.Replace(short, key, old, next); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected cancellation during conflict, got %v", err)
	}
	done := make(chan error, 1)
	go func() { time.Sleep(90 * time.Millisecond); done <- f.Close() }()
	err = l.Replace(ctx, key, old, next)
	if closeErr := <-done; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Replace(ctx, key, old, old); !errors.Is(err, ErrConflict) {
		t.Fatalf("outdated replacement returned %v", err)
	}
	got, err := l.Get(ctx, key)
	if err != nil || string(got) != "after" {
		t.Fatal("incorrect contents", err)
	}
}
