package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/maint"
)

type Overview struct {
	app.DesktopPlanState
	Plan          string
	Config        string
	NeedsSetup    bool
	NeedsRecovery bool
	Pending       bool
	Error         string
}

type Service struct {
	mu                    sync.Mutex
	planName              atomic.Pointer[string]
	operationMu           sync.Mutex
	operationDone         chan struct{}
	shuttingDown          bool
	operationStop         context.CancelFunc
	onLine                func(string)
	onProgress            func(app.OperationProgress)
	onAgentStatus         func(app.Plan, app.DesktopPlanState)
	onAgentActivity       func(bool)
	onMaintenanceActivity func(string)
	onAgentAttention      func(bool)
	onBackupActivity      func([]scheduledBackup)
	onNotify              func(string, string) error
	notificationOptions   atomic.Pointer[notificationOptions]
}

func (s *Service) selectedPlan() string {
	if name := s.planName.Load(); name != nil {
		return *name
	}
	return "default"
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
			s.planName.Store(&name)
			s.mu.Unlock()
			return nil
		}
	}
	return fmt.Errorf("backup plan %q does not exist", name)
}

func (s *Service) RemovePlan(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	plans, err := s.Plans()
	if err != nil {
		return "", err
	}
	saved, err := app.RemovePlan(app.DefaultConfigPath(), name)
	if err != nil {
		return "", err
	}
	if s.selectedPlan() == name {
		next := "default"
		for _, plan := range plans {
			if plan.Name != name {
				next = plan.Name
				break
			}
		}
		s.planName.Store(&next)
	}
	return fmt.Sprintf("Backups and recovery kit kept. Plan settings saved in %s.", saved), nil
}

func longOperation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "database":
		return len(args) > 1 && args[1] == "replay"
	case "backup", "restore", "verify", "prune", "replica":
		return true
	}
	return false
}

func setupState(config string) (bool, bool) {
	if app.PlanRemoved(config) {
		return true, false
	}
	if app.DesktopSetupPending(config) {
		return true, false
	}
	vaultPath, secretPath, publicPath := app.DesktopSetupFiles(config)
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
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if longOperation(args) {
		var finish func()
		ctx, finish = s.operationContext(ctx)
		defer finish()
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
				if omitted, partial := err.(app.PartialBackupError); partial {
					// The UI will issue a single success notification with the count.
					if omitted.Informational() {
						return result, err
					}
					title = "Partial backup saved"
				}
			case "restore":
				category, title = "backup-failure", "Restore failed"
				if _, partial := err.(maint.PartialRestoreError); partial {
					title = "Partial restore completed"
				}
			}
			_ = s.notifyFor(category, title, "See Activity for details.")
		}
		return result, err
	}
	return result, nil
}

// Do not leave a filesystem helper running after Quit. The window can still
// close to the tray without interrupting an active read-only volume.
func (s *Service) shutdown() {
	s.operationMu.Lock()
	s.shuttingDown = true
	if s.operationStop != nil {
		s.operationStop()
	}
	done := s.operationDone
	s.operationMu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(60 * time.Second):
		}
	}
}
func (s *Service) mountContext() (context.Context, func()) {
	return s.operationContext(context.Background())
}
func (s *Service) operationContext(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	s.operationMu.Lock()
	done := make(chan struct{})
	s.operationDone = done
	s.operationStop = cancel
	if s.shuttingDown {
		cancel()
	}
	s.operationMu.Unlock()
	if s.onProgress != nil {
		ctx = app.WithOperationProgress(ctx, s.onProgress)
	}
	return ctx, func() {
		s.operationMu.Lock()
		close(done)
		if s.operationDone == done {
			s.operationDone = nil
			s.operationStop = nil
		}
		s.operationMu.Unlock()
		cancel()
	}
}

const cancellationMessage = "Cancellation requested. " + productName + " will finish the current safe step and release its repository lock."

func (s *Service) CancelOperation() (string, error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.operationStop == nil {
		return "", errors.New("no operation is running")
	}
	s.operationStop()
	return cancellationMessage, nil
}

func (s *Service) Overview() Overview {
	name := s.selectedPlan()
	config, err := app.PlanConfigPath(app.DefaultConfigPath(), name)
	result := Overview{Plan: name, Config: config}
	if err != nil {
		result.NeedsSetup, result.Error = true, err.Error()
		return result
	}
	result.NeedsSetup, result.NeedsRecovery = setupState(result.Config)
	result.Pending = result.NeedsSetup && app.DesktopSetupPending(result.Config)
	if result.NeedsSetup {
		return result
	}
	result.DesktopPlanState, err = app.ReadDesktopPlan(config)
	if err != nil {
		result.Error = err.Error()
	}
	return result
}

func (s *Service) Health(ctx context.Context, config string) (maint.VerificationStatus, error) {
	return app.ReadDesktopHealth(ctx, config)
}

func (s *Service) AddDatabase(request app.DesktopDatabase) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return app.AddDesktopDatabaseAt(request, s.selectedPlan())
}
func (s *Service) RemoveDatabase(job string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return app.RemoveDesktopDatabaseAt(job, s.selectedPlan())
}

func (s *Service) Setup(request app.DesktopSetup) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := app.SetupDesktop(context.Background(), request)
	if err == nil && request.PlanName != "" {
		s.planName.Store(&request.PlanName)
	}
	return result, err
}

func (s *Service) ResumeSetup(plan string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, err := app.ResumeDesktopSetup(context.Background(), plan)
	if err == nil {
		s.planName.Store(&plan)
	}
	return result, err
}

func (s *Service) AddDirectory(name string) (string, error) {
	return s.addDirectoryAt(s.configPath(), name)
}

func (s *Service) addDirectoryAt(config, name string) (string, error) {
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
	return s.runAt(context.Background(), config, "source", "add", filepath.Clean(name))
}

func (s *Service) RemoveDirectory(name string) (string, error) {
	return s.removeDirectoryAt(s.configPath(), name)
}

func (s *Service) removeDirectoryAt(config, name string) (string, error) {
	if !filepath.IsAbs(name) {
		return "", errors.New("choose an absolute directory path")
	}
	return s.runAt(context.Background(), config, "source", "remove", filepath.Clean(name))
}

func (s *Service) BackupNow() (string, error) { return s.backupNow(context.Background()) }

func (s *Service) backupNow(ctx context.Context) (string, error) {
	return s.run(ctx, "backup", "--all")
}
func (s *Service) Verify(full bool) (string, error) {
	if full {
		return s.run(context.Background(), "verify", "--full", "--restore-test")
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

func (s *Service) RestorePaths(snapshot string, paths []string, destination string) (string, error) {
	if !filepath.IsAbs(destination) || len(paths) == 0 {
		return "", errors.New("choose paths and an absolute restore destination")
	}
	encoded, err := json.Marshal(paths)
	if err != nil {
		return "", err
	}
	if len(encoded) > 16<<10 {
		return "", errors.New("too many selected paths; choose their parent folder")
	}
	return s.run(context.Background(), "restore", snapshot, "--to", filepath.Clean(destination), "--paths-json", string(encoded))
}

func (s *Service) RestoreOffline(history app.DesktopHistory, snapshot, selection, destination string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, finish := s.operationContext(context.Background())
	defer finish()
	if s.onProgress != nil {
		s.onProgress(app.OperationProgress{Phase: app.PhaseConnect})
	}
	err := history.RestoreOffline(ctx, snapshot, selection, destination)
	if err != nil {
		return "", err
	}
	return tr("Files restored to %s", destination), nil
}

func (s *Service) RestoreOfflinePaths(history app.DesktopHistory, snapshot string, paths []string, destination string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, finish := s.operationContext(context.Background())
	defer finish()
	if s.onProgress != nil {
		s.onProgress(app.OperationProgress{Phase: app.PhaseConnect})
	}
	if err := history.RestoreOfflinePaths(ctx, snapshot, paths, destination); err != nil {
		return "", err
	}
	return tr("Files restored to %s", destination), nil
}
func (s *Service) Schedule(backup, verify, prune, clock string) (string, error) {
	return s.scheduleAt(s.configPath(), app.AgentSchedule{Backup: backup, Verify: verify, Prune: prune, DailyTime: clock})
}

func (s *Service) scheduleAt(config string, changes app.AgentSchedule) (string, error) {
	args := []string{"agent", "schedule"}
	for _, option := range []struct{ flag, value string }{
		{"--backup", changes.Backup}, {"--verify", changes.Verify}, {"--prune", changes.Prune}, {"--time", changes.DailyTime}, {"--protection-max-age", changes.ProtectionMaxAge}, {"--restore-drill", changes.RestoreDrill}, {"--source-snapshots", changes.SourceSnapshots},
	} {
		if option.value != "" {
			args = append(args, option.flag, option.value)
		}
	}
	if len(args) == 2 {
		return "", errors.New("choose at least one schedule setting")
	}
	return s.runAt(context.Background(), config, args...)
}
func (s *Service) AgentEnable() (string, error) {
	return changeAgent("enable")
}
func (s *Service) AgentDisable() (string, error) {
	return changeAgent("disable")
}
func changeAgent(action string) (string, error) {
	if err := app.CheckDesktopAgentProfile(); err != nil {
		return "", err
	}
	return privilegedAgent(action)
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
