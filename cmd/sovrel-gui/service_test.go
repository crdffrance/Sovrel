//go:build darwin || windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSetupStateDetectsIncompleteVault(t *testing.T) {
	admin := t.TempDir()
	config := filepath.Join(admin, "config.yaml")
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(admin, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if setup, recover := setupState(config); !setup || recover {
		t.Fatalf("fresh install: setup=%v recover=%v", setup, recover)
	}
	write("vault.json")
	if setup, recover := setupState(config); !setup || !recover {
		t.Fatalf("missing configuration: setup=%v recover=%v", setup, recover)
	}
	write("config.yaml")
	write("recovery-public.json")
	if setup, recover := setupState(config); !setup || !recover {
		t.Fatalf("missing secret: setup=%v recover=%v", setup, recover)
	}
	write("secret")
	if setup, recover := setupState(config); setup || recover {
		t.Fatalf("complete installation: setup=%v recover=%v", setup, recover)
	}
}

func TestCancelOperationSignalsActiveContext(t *testing.T) {
	service := &Service{}
	if _, err := service.CancelOperation(); err == nil {
		t.Fatal("cancellation succeeded without an active operation")
	}
	ctx, cancel := context.WithCancel(context.Background())
	service.operationStop = cancel
	message, err := service.CancelOperation()
	if err != nil || message == "" || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("operation was not cancelled: %q, %v, %v", message, err, ctx.Err())
	}
}
