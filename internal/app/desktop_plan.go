package app

import (
	"io"
	"time"
)

func DesktopErrorMessage(config string, err error) string {
	if c, readErr := readConfig(config); readErr == nil {
		journal := newRunLog(io.Discard)
		journal.protect(c)
		return journal.redact(err.Error())
	}
	return err.Error()
}

type DesktopSource struct {
	Job  string
	Path string
}

type DesktopDatabaseSource struct {
	Job      string
	Engine   string
	Database string
}

type DesktopPlanState struct {
	DisplayName    string
	Destination    string
	BackupInterval string
	BackupTime     string
	VerifyInterval string
	PruneInterval  string
	AgentRunning   bool
	ActiveTask     string
	NextBackup     time.Time
	LastSuccess    time.Time
	LastAttempt    time.Time
	LastVerify     time.Time
	LastPrune      time.Time
	VerifySuccess  time.Time
	PruneSuccess   time.Time
	BackupError    string
	VerifyError    string
	PruneError     string
	Sources        []DesktopSource
	Databases      []DesktopDatabaseSource
}

// ReadDesktopPlan returns local state. A slow or unreachable repository cannot
// delay the source list or the controls used to fix a plan.
func ReadDesktopPlan(config string) (DesktopPlanState, error) {
	c, err := readConfig(config)
	if err != nil {
		return DesktopPlanState{}, err
	}
	result := DesktopPlanState{
		DisplayName: c.DisplayName, Destination: planDestination(c), BackupInterval: backupScheduleLabel(c), BackupTime: c.BackupTime,
		VerifyInterval: maintenanceScheduleLabel(c.VerifyInterval), PruneInterval: maintenanceScheduleLabel(c.PruneInterval),
	}
	for _, job := range c.Jobs {
		for _, source := range job.Roots {
			result.Sources = append(result.Sources, DesktopSource{Job: job.Name, Path: source.Path})
		}
		if job.Database != nil {
			result.Databases = append(result.Databases, DesktopDatabaseSource{Job: job.Name, Engine: job.Database.Engine, Database: job.Database.Name})
		}
	}
	state, err := readDaemonState(c.CacheDir)
	if err != nil {
		return result, err
	}
	result.AgentRunning, err = daemonRunning(c.CacheDir)
	if result.AgentRunning {
		result.ActiveTask, result.NextBackup = state.Running, state.Next
	}
	result.LastSuccess, result.BackupError = state.LastSuccess, state.LastError
	result.LastAttempt, result.LastVerify, result.LastPrune = state.LastAttempt, state.Verify.LastAttempt, state.Prune.LastAttempt
	result.VerifySuccess, result.PruneSuccess = state.Verify.LastSuccess, state.Prune.LastSuccess
	result.VerifyError, result.PruneError = state.Verify.LastError, state.Prune.LastError
	for _, target := range []*string{&result.BackupError, &result.VerifyError, &result.PruneError} {
		if *target != "" {
			journal := newRunLog(io.Discard)
			journal.protect(c)
			*target = journal.redact(*target)
		}
	}
	return result, err
}
