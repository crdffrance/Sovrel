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
	"sync/atomic"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/app"
)

type Overview struct {
	Plan          string `json:"plan"`
	Version       string `json:"version"`
	Host          string `json:"host"`
	Config        string `json:"config"`
	Destination   string `json:"destination"`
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
	mu                  sync.Mutex
	planName            string
	operationMu         sync.Mutex
	operationStop       context.CancelFunc
	onLine              func(string)
	onNotify            func(string, string) error
	onQuit              func()
	notificationOptions atomic.Pointer[notificationOptions]
}

func (s *Service) selectedPlan() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.planName == "" {
		return "default"
	}
	return s.planName
}

func (s *Service) configPath() string {
	name := s.selectedPlan()
	path, _ := app.PlanConfigPath(app.DefaultConfigPath(), name)
	return path
}

func (s *Service) Plans() ([]app.Plan, error) {
	return app.ListPlans(app.DefaultConfigPath())
}

func (s *Service) PlanInfo() ([]app.PlanInfo, error) {
	return app.ListPlanInfo(app.DefaultConfigPath())
}

func (s *Service) SelectPlan(name string) error {
	plans, err := s.Plans()
	if err != nil {
		return err
	}
	for _, plan := range plans {
		if plan.Name == name {
			s.mu.Lock()
			s.planName = name
			s.mu.Unlock()
			return nil
		}
	}
	return fmt.Errorf("backup plan %q does not exist", name)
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
	vaultPath := filepath.Join(admin, "vault.json")
	secretPath := filepath.Join(admin, "secret")
	publicPath := filepath.Join(admin, "recovery-public.json")
	data, configErr := os.ReadFile(config)
	if configErr == nil {
		var paths struct {
			Vault  string `yaml:"local_vault"`
			Secret string `yaml:"secret_file"`
			Public string `yaml:"recovery_public_key"`
		}
		if yaml.Unmarshal(data, &paths) == nil {
			if paths.Vault != "" {
				vaultPath = paths.Vault
			}
			if paths.Secret != "" {
				secretPath = paths.Secret
			}
			if paths.Public != "" {
				publicPath = paths.Public
			}
		}
	}
	_, vaultErr := os.Stat(vaultPath)
	if !errors.Is(configErr, os.ErrNotExist) && !errors.Is(vaultErr, os.ErrNotExist) {
		for _, required := range []string{secretPath, publicPath} {
			if _, err := os.Stat(required); errors.Is(err, os.ErrNotExist) {
				return true, true
			}
		}
	}
	recover := errors.Is(configErr, os.ErrNotExist) && vaultErr == nil
	return errors.Is(configErr, os.ErrNotExist) || errors.Is(vaultErr, os.ErrNotExist), recover
}

func (s *Service) run(ctx context.Context, args ...string) (string, error) {
	config, err := app.PlanConfigPath(app.DefaultConfigPath(), s.selectedPlan())
	if err != nil {
		return "", err
	}
	return s.runAt(ctx, config, args...)
}

func (s *Service) runAt(ctx context.Context, config string, args ...string) (string, error) {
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
	logs := &activityWriter{emit: s.onLine}
	command := append([]string{"--config", config}, args...)
	err := app.Run(ctx, command, &output, logs)
	result := strings.TrimSpace(output.String() + "\n" + logs.String())
	if err != nil {
		if longOperation(args) && !errors.Is(err, context.Canceled) {
			category, title := "maintenance-failure", "Backup maintenance failed"
			switch args[0] {
			case "backup":
				category, title = "backup-failure", "Backup failed"
			case "restore":
				category, title = "backup-failure", "Restore failed"
			}
			_ = s.notifyFor(category, title, "Open Sovrel to review the error and retry.")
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
	name := s.selectedPlan()
	config, err := app.PlanConfigPath(app.DefaultConfigPath(), name)
	result := Overview{Version: app.Version, Plan: name, Config: config}
	if err != nil {
		result.NeedsSetup, result.Error = true, err.Error()
		return result
	}
	result.Destination, _ = app.PlanDestination(result.Config)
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
		value, err := s.runAt(ctx, result.Config, item.args...)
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
	return app.AddDesktopDatabaseAt(request, s.planName)
}
func (s *Service) RemoveDatabase(job string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return app.RemoveDesktopDatabaseAt(job, s.planName)
}

func (s *Service) Setup(request app.DesktopSetup) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := app.SetupDesktop(context.Background(), request)
	if err == nil && request.PlanName != "" {
		s.planName = request.PlanName
	}
	return result, err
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
