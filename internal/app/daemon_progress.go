package app

import (
	"context"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
)

// AgentBackupProgress is the small, displayable part of the current backup.
// The state file never needs individual file paths or snapshot contents.
type AgentBackupProgress struct {
	ForecastAt   time.Time       `json:"forecast_at,omitzero"`
	Forecast     *fleet.Forecast `json:"forecast,omitempty"`
	Phase        OperationPhase  `json:"phase"`
	Job          string          `json:"job,omitempty"`
	Files        int64           `json:"files"`
	Done         int64           `json:"bytes_done"`
	Total        int64           `json:"bytes_total"`
	PendingPacks int64           `json:"pending_pack_bytes,omitempty"`
	SQLExported  int64           `json:"sql_exported,omitempty"`
	Reused       int64           `json:"bytes_reused,omitempty"`
	Saved        int64           `json:"compression_saved,omitempty"`
	Uploaded     int64           `json:"bytes_uploaded"`
	Estimated    bool            `json:"estimated,omitempty"`
	Speed        TransferSpeed   `json:"speed"`
}

// Heartbeats may continue while the worker is waiting for storage.
// Keep counters but never repeat an old ETA as a fresh estimate.
func (p AgentBackupProgress) forecastAt(now time.Time) *fleet.Forecast {
	if p.Forecast == nil {
		return nil
	}
	f := *p.Forecast
	if age := now.Sub(p.ForecastAt); age < 0 || age >= transferIdleTimeout {
		f.ETASeconds = 0
	}
	return &f
}

func (p AgentBackupProgress) Operation() OperationProgress {
	return OperationProgress{
		Phase: p.Phase, Job: p.Job, Done: p.Done, Total: p.Total, Estimated: p.Estimated,
		Stats: model.Stats{
			Files: p.Files, ProcessedBytes: p.Done, UploadedBytes: p.Uploaded,
			PendingPackBytes: p.PendingPacks, SQLExportedBytes: p.SQLExported,
			ReusedBytes: p.Reused, SavedBytes: p.Saved,
		},
	}
}

func observeDaemonBackup(ctx context.Context, cache string, state *daemonState, journal *runLog) context.Context {
	if state.ActiveRun != nil || state.terminal.late != nil {
		ctx = context.WithValue(ctx, terminalKey{}, state.terminal)
	}
	state.cycleUploaded = 0
	state.cyclePointCount = 0
	state.cyclePoints = nil
	var rate TransferRate
	var lastWrite time.Time
	var writeFailed bool
	return WithOperationProgress(ctx, func(p OperationProgress) {
		now := time.Now()
		state.traceProgress(p, now)
		if p.consoleCode != "" {
			if state.ActiveRun != nil && !writeFailed {
				if err := saveDaemonState(cache, *state); err != nil {
					writeFailed = true
					journal.warn("Could not publish operation event.")
				}
			}
			return
		}
		rate.Update(p, now)
		if p.Phase == PhaseSaved {
			state.cycleUploaded += p.Stats.UploadedBytes
			state.recordConsolePoint(p)
		}
		previous := state.BackupProgress
		if previous == nil || p.Phase != previous.Phase || p.Job != previous.Job || now.Sub(lastWrite) >= time.Second {
			lastWrite = now
			done := p.Done
			if p.Phase == PhaseSaved {
				done = p.Stats.ProcessedBytes

			}
			state.BackupProgress = &AgentBackupProgress{
				Phase: p.Phase, Job: p.Job, Files: p.Stats.Files, Done: done, Total: p.Total,
				SQLExported: p.Stats.SQLExportedBytes, Reused: p.Stats.ReusedBytes, Saved: p.Stats.SavedBytes,
				ForecastAt: now, Forecast: p.forecast, PendingPacks: p.Stats.PendingPackBytes, Uploaded: p.Stats.UploadedBytes, Estimated: p.Estimated, Speed: rate.Speed(),
			}
			err := saveDaemonState(cache, *state)
			if err != nil && !writeFailed {
				journal.warn("Could not publish scheduled backup progress: %v", err)
			}
			writeFailed = err != nil
		}
		reportOperation(ctx, p)
	})
}
