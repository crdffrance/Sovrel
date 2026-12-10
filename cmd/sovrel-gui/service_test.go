package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopAgentControlKeepsProfilesSeparate(t *testing.T) {
	t.Setenv("SOVREL_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	service := &Service{}
	for _, action := range []func() (string, error){service.AgentEnable, service.AgentDisable} {
		if _, err := action(); err == nil || !strings.Contains(err.Error(), "desktop agent controls the installed profile") {
			t.Fatalf("custom profile reached the installed agent: %v", err)
		}
	}
}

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

func TestSetupStateUsesConfiguredLocalFiles(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config.yaml")
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(state, "vault.json"), filepath.Join(state, "secret"), filepath.Join(state, "public.json")}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	contents := "local_vault: " + paths[0] + "\nsecret_file: " + paths[1] + "\nrecovery_public_key: " + paths[2] + "\n"
	if err := os.WriteFile(config, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if setup, recover := setupState(config); setup || recover {
		t.Fatalf("complete configured state: setup=%v recover=%v", setup, recover)
	}
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}
	if setup, recover := setupState(config); !setup || !recover {
		t.Fatalf("missing configured secret: setup=%v recover=%v", setup, recover)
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

func TestServiceSelectsIndependentPlan(t *testing.T) {
	root := t.TempDir()
	defaultConfig := filepath.Join(root, "config.yaml")
	planConfig := filepath.Join(root, "plans", "photos", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(planConfig), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{defaultConfig, planConfig} {
		if err := os.WriteFile(path, []byte("host: test\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SOVREL_CONFIG", defaultConfig)
	service := &Service{}
	if service.configPath() != defaultConfig {
		t.Fatal("default plan was not selected")
	}
	if err := service.SelectPlan("photos"); err != nil {
		t.Fatal(err)
	}
	if service.configPath() != planConfig {
		t.Fatalf("selected path: %s", service.configPath())
	}
	if err := service.SelectPlan("missing"); err == nil {
		t.Fatal("selected missing plan")
	}
	if service.configPath() != planConfig {
		t.Fatal("failed selection changed active plan")
	}
}
