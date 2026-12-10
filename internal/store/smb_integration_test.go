package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestSMBIntegration(t *testing.T) {
	share := os.Getenv("SOVREL_TEST_SMB_SHARE")
	if share == "" {
		t.Skip("set SOVREL_TEST_SMB_SHARE for a disposable share")
	}
	port, err := strconv.Atoi(os.Getenv("SOVREL_TEST_SMB_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	config := Config{Prefix: fmt.Sprintf("sovrel-test-%d", time.Now().UnixNano()), SMB: &SMBConfig{
		Share: share, Username: os.Getenv("SOVREL_TEST_SMB_USER"), Password: os.Getenv("SOVREL_TEST_SMB_PASSWORD"), Port: port,
	}}
	if err := CheckAccess(ctx, Config{SMB: config.SMB}); err != nil {
		t.Fatalf("check access to the share root: %v", err)
	}
	s, err := New(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.(*smbStore).Close()
	if err := s.PutNew(ctx, "data/one", []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutNew(ctx, "data/one", []byte("duplicate")); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate put: %v", err)
	}
	value, err := s.Get(ctx, "data/one")
	if err != nil || !bytes.Equal(value, []byte("old")) {
		t.Fatalf("get: %q, %v", value, err)
	}
	cas := s.(CASStore)
	if err := cas.Replace(ctx, "data/one", []byte("wrong"), []byte("new")); !errors.Is(err, ErrConflict) {
		t.Fatalf("CAS conflict: %v", err)
	}
	if err := cas.Replace(ctx, "data/one", []byte("old"), []byte("new")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); errs <- s.PutNew(ctx, "data/race", []byte{byte(i)}) }(i)
	}
	wg.Wait()
	close(errs)
	wins := 0
	for err := range errs {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrExists) {
			t.Errorf("concurrent put: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("expected one winner, got %d", wins)
	}
	keys, err := s.List(ctx, "data/")
	if err != nil || len(keys) != 2 {
		t.Fatalf("list: %v, %v", keys, err)
	}
	if err := s.Delete(ctx, "data/one"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "data/one"); err != nil {
		t.Fatal(err)
	}
}
