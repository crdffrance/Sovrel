//go:build darwin || windows

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	"sovrel.local/sovrel/internal/app"
)

type Overview struct {
	Version       string `json:"version"`
	Host          string `json:"host"`
	Config        string `json:"config"`
	NeedsSetup    bool   `json:"needsSetup"`
	NeedsRecovery bool   `json:"needsRecovery"`
	Status        string `json:"status"`
	Agent         string `json:"agent"`
	Sources       string `json:"sources"`
	Databases     string `json:"databases"`
	Snapshots     string `json:"snapshots"`
	Error         string `json:"error,omitempty"`
}

type Service struct {
	mu            sync.Mutex
	operationMu   sync.Mutex
	operationStop context.CancelFunc
	events        *application.EventManager
	notifications *notifications.NotificationService
}

func longOperation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "backup", "restore", "verify", "prune", "replica":
		return true
	}
	return false
}

func setupState(config string) (bool, bool) {
	admin := filepath.Dir(config)
	_, configErr := os.Stat(config)
	_, vaultErr := os.Stat(filepath.Join(admin, "vault.json"))
	recover := false
	if vaultErr == nil {
		for _, required := range []string{config, filepath.Join(admin, "secret"), filepath.Join(admin, "recovery-public.json")} {
			if _, err := os.Stat(required); errors.Is(err, os.ErrNotExist) {
				recover = true
				break
			}
		}
	}
	return errors.Is(configErr, os.ErrNotExist) || errors.Is(vaultErr, os.ErrNotExist) || recover, recover
}

func (s *Service) run(ctx context.Context, args ...string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if longOperation(args) {
		var stop context.CancelFunc
		ctx, stop = context.WithCancel(ctx)
		s.operationMu.Lock()
		s.operationStop = stop
		s.operationMu.Unlock()
		defer func() {
			s.operationMu.Lock()
			s.operationStop = nil
			s.operationMu.Unlock()
			stop()
		}()
	}
	var output bytes.Buffer
	logs := &activityWriter{emit: func(line string) {
		if s.events != nil {
			s.events.Emit("operation:line", line)
		}
	}}
	command := append([]string{"--config", app.DefaultConfigPath()}, args...)
	err := app.Run(ctx, command, &output, logs)
	result := strings.TrimSpace(output.String() + "\n" + logs.String())
	if err != nil {
		if longOperation(args) && !errors.Is(err, context.Canceled) {
			_ = s.notify("Sovrel operation failed", "Open Sovrel to review the error and retry.")
		}
		return result, err
	}
	return result, nil
}

func (s *Service) CancelOperation() (string, error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.operationStop == nil {
		return "", errors.New("no operation is running")
	}
	s.operationStop()
	return "Cancellation requested. Sovrel will finish the current safe step and release its repository lock.", nil
}

func (s *Service) Overview() Overview {
	result := Overview{Version: app.Version, Config: app.DefaultConfigPath()}
	result.Host, _ = os.Hostname()
	if result.Host == "" {
		result.Host = "backup-host"
	}
	result.NeedsSetup, result.NeedsRecovery = setupState(result.Config)
	if result.NeedsSetup {
		return result
	}
	ctx := context.Background()
	for _, item := range []struct {
		args []string
		dest *string
	}{
		{[]string{"status"}, &result.Status},
		{[]string{"agent", "status"}, &result.Agent},
		{[]string{"list", "files"}, &result.Sources},
		{[]string{"database", "list"}, &result.Databases},
		{[]string{"snapshots"}, &result.Snapshots},
	} {
		value, err := s.run(ctx, item.args...)
		*item.dest = value
		if err != nil && result.Error == "" {
			result.Error = err.Error()
		}
	}
	return result
}

func (s *Service) AddDatabase(request app.DesktopDatabase) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return app.AddDesktopDatabase(request)
}
func (s *Service) RemoveDatabase(job string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return app.RemoveDesktopDatabase(job)
}

func (s *Service) Setup(request app.DesktopSetup) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return app.SetupDesktop(context.Background(), request)
}

func (s *Service) ChooseDirectory() (string, error) {
	return application.Get().Dialog.OpenFile().CanChooseDirectories(true).CanChooseFiles(false).
		SetTitle("Choose a directory").PromptForSingleSelection()
}

func (s *Service) AddDirectory(name string) (string, error) {
	if !filepath.IsAbs(name) {
		return "", errors.New("choose an absolute directory path")
	}
	info, err := os.Stat(name)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("source must be a directory")
	}
	return s.run(context.Background(), "source", "add", filepath.Clean(name))
}

func (s *Service) RemoveDirectory(name string) (string, error) {
	if !filepath.IsAbs(name) {
		return "", errors.New("choose an absolute directory path")
	}
	return s.run(context.Background(), "source", "remove", filepath.Clean(name))
}

func (s *Service) BackupNow() (string, error) { return s.run(context.Background(), "backup", "--all") }
func (s *Service) Verify(full bool) (string, error) {
	if full {
		return s.run(context.Background(), "verify", "--full")
	}
	return s.run(context.Background(), "verify")
}
func (s *Service) Prune(apply bool) (string, error) {
	if apply {
		return s.run(context.Background(), "prune", "--apply")
	}
	return s.run(context.Background(), "prune", "--dry-run")
}
func (s *Service) Restore(snapshot, selectedPath, destination string) (string, error) {
	if !filepath.IsAbs(destination) {
		return "", errors.New("choose an absolute restore destination")
	}
	if snapshot == "" {
		snapshot = "latest"
	}
	args := []string{"restore", snapshot, "--to", filepath.Clean(destination)}
	if selectedPath != "" {
		args = append(args, "--path", selectedPath)
	}
	return s.run(context.Background(), args...)
}
func (s *Service) Schedule(backup, verify, prune, clock string) (string, error) {
	args := []string{"agent", "schedule"}
	if backup != "" {
		args = append(args, "--backup", backup)
	}
	if verify != "" {
		args = append(args, "--verify", verify)
	}
	if prune != "" {
		args = append(args, "--prune", prune)
	}
	if clock != "" {
		args = append(args, "--time", clock)
	}
	if len(args) == 2 {
		return "", errors.New("choose at least one schedule setting")
	}
	return s.run(context.Background(), args...)
}
func (s *Service) AgentEnable() (string, error) {
	return privilegedAgent("enable")
}
func (s *Service) AgentDisable() (string, error) {
	return privilegedAgent("disable")
}
func (s *Service) ReplicaSync() (string, error) {
	return s.run(context.Background(), "replica", "sync")
}
func (s *Service) Unlock(token string) (string, error) {
	if len(token) < 16 || len(token) > 128 {
		return "", fmt.Errorf("invalid lock token")
	}
	return s.run(context.Background(), "unlock", "--token", token)
}
