package app

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/vault"
)

func desktopPlanLabel(vaultPath string) string {
	if vaultPath == "" {
		return ""
	}
	file := filepath.Join(filepath.Dir(vaultPath), "display-name")
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024 {
		return ""
	}
	label, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(label))
}

func desktopPlanEncryption(vaultPath string) string {
	if vaultPath == "" {
		return ""
	}
	mode, _ := vault.LocalEncryption(vaultPath)
	return mode
}

func DesktopErrorMessage(config string, err error) string {
	if c, readErr := readConfig(config); readErr == nil {
		journal := newRunLog(io.Discard)
		journal.protect(c)
		return journal.redact(err.Error())
	}
	return err.Error()
}

type DesktopSource struct {
	Root    string
	Exclude []string
	Job     string
	Path    string
}

type DesktopCapture struct{ Job, Kind, Source string }

type DesktopDatabaseSource struct {
	Job      string
	Engine   string
	Database string
}

type DesktopPlanState struct {
	Omission                                   string
	Captures                                   []DesktopCapture
	Days                                       []DaySummary
	HasReplica, PreferRecoveryKit              bool
	ChangeAlert                                string
	PauseUntil                                 time.Time
	RestoreDrill, SourceSnapshots              string
	DisplayName                                string
	Destination                                string
	DestinationLabel                           string
	BackupInterval                             string
	ProtectionMaxAge                           string
	BackupTime                                 string
	VerifyInterval                             string
	PruneInterval                              string
	RetentionDays                              int
	Retention                                  *maint.RetentionTiers
	Compression                                string
	Encryption                                 string
	AgentRunning                               bool
	AgentAccount                               string
	AgentError                                 string
	LegacyAgent                                bool
	ActiveTask                                 string
	BackupID                                   string
	BackupProgress                             *AgentBackupProgress
	NextBackup                                 time.Time
	NextBackupIsRetry                          bool
	LastSuccess                                time.Time
	LastComplete, LastPartial, ProtectionSince time.Time
	LastCompletedRun                           time.Time
	LastScheduledSuccess                       time.Time
	LastAttempt                                time.Time
	LastVerify                                 time.Time
	LastPrune                                  time.Time
	VerifySuccess                              time.Time
	PruneSuccess                               time.Time
	BackupError                                string
	BackupDeferred                             string
	SkipLockedFiles                            bool
	SkippedLockedFiles                         int64
	SkippedSourceEntries                       int64
	VerifyError                                string
	PruneError                                 string
	Sources                                    []DesktopSource
	Databases                                  []DesktopDatabaseSource
}

// ReadDesktopPlan returns local state. A slow or unreachable repository cannot
// delay the source list or the controls used to fix a plan.
func ReadDesktopPlan(config string) (DesktopPlanState, error) {
	c, err := readConfig(config)
	if err != nil {
		return DesktopPlanState{}, err
	}
	c = effectiveSchedule(config, c)
	result := DesktopPlanState{HasReplica: c.Replica != nil, PauseUntil: c.PauseUntil, ChangeAlert: pendingAlert(c), RestoreDrill: c.RestoreDrill, SourceSnapshots: c.SourceSnapshots,
		DisplayName: desktopPlanLabel(c.LocalVault), Destination: planDestination(c), DestinationLabel: planDestinationLabel(c),
		BackupInterval: backupScheduleLabel(c), BackupTime: c.BackupTime, ProtectionMaxAge: c.ProtectionMaxAge,
		SkipLockedFiles: c.skipLockedFiles(),
		RetentionDays:   c.RetentionDays, Retention: c.Retention, Compression: c.Compression,
		Encryption: desktopPlanEncryption(c.LocalVault),
		// Prefer a kit for locally generated secrets, without guessing whether
		// a phrase was enrolled on another computer or probing the repository.
		PreferRecoveryKit: c.SecretMode == "file",
		VerifyInterval:    maintenanceScheduleLabel(c.VerifyInterval), PruneInterval: maintenanceScheduleLabel(c.PruneInterval),
	}
	_ = readSummary(c, "protection-days", &result.Days)
	for _, job := range c.Jobs {
		if job.Capture != nil {
			result.Captures = append(result.Captures, DesktopCapture{job.Name, job.Capture.Kind, job.Capture.Source})
		}
		for _, source := range job.Roots {
			result.Sources = append(result.Sources, DesktopSource{Job: job.Name, Path: source.Path, Root: source.Name, Exclude: source.Exclude})
		}
		if job.Database != nil {
			result.Databases = append(result.Databases, DesktopDatabaseSource{Job: job.Name, Engine: job.Database.Engine, Database: databaseSourceName(job.Database)})
		}
	}
	state, err := readDaemonState(c.CacheDir)
	if err != nil {
		result.AgentError = readWindowsAgentFailure(config, time.Time{})
		if result.AgentError == "" {
			result.AgentError = "Cannot read background agent status."
		}
		return result, err
	}
	result.LastScheduledSuccess = state.LastSuccess
	state = state.withManualBackup(c.CacheDir)
	locked, err := daemonRunning(c.CacheDir)
	result.AgentRunning = locked && state.PID > 0
	if !result.AgentRunning {
		result.AgentError = readWindowsAgentFailure(config, state.Started)
	}
	if result.AgentRunning {
		result.AgentAccount = state.Account
		result.LegacyAgent = runtime.GOOS == "windows" && state.Version == "" && !state.Started.IsZero()
		result.ActiveTask = state.Running
		result.NextBackup, result.NextBackupIsRetry = scheduledBackupStatus(time.Now(), state, c)
		if backupScheduleLabel(c) != "off" {
			result.BackupDeferred = state.BackupDeferred
		}
		if state.Running == "backup" {
			result.BackupID, result.BackupProgress = state.BackupID, state.BackupProgress
		}
	}
	result.LastCompletedRun = state.completion()
	result.LastComplete, result.LastPartial, result.ProtectionSince = state.LastComplete, state.LastPartial, state.ProtectionSince
	result.LastSuccess, result.BackupError = state.LastSuccess, state.LastError
	result.Omission = state.Omission
	result.SkippedLockedFiles = state.SkippedLockedFiles
	result.SkippedSourceEntries = state.SkippedSourceEntries
	result.LastAttempt, result.LastVerify, result.LastPrune = state.LastAttempt, state.Verify.LastAttempt, state.Prune.LastAttempt
	result.VerifySuccess, result.PruneSuccess = state.Verify.LastSuccess, state.Prune.LastSuccess
	result.VerifyError, result.PruneError = state.Verify.LastError, state.Prune.LastError
	for _, target := range []*string{&result.BackupError, &result.BackupDeferred, &result.VerifyError, &result.PruneError} {
		if *target != "" {
			journal := newRunLog(io.Discard)
			journal.protect(c)
			*target = journal.redact(*target)
		}
	}
	return result, err
}
