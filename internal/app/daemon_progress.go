package app

import (
	"context"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// AgentBackupProgress is the small, displayable part of the current backup.
// The state file never needs individual file paths or snapshot contents.
type AgentBackupProgress struct {
	Phase     OperationPhase `json:"phase"`
	Job       string         `json:"job,omitempty"`
	Files     int64          `json:"files"`
	Done      int64          `json:"bytes_done"`
	Total     int64          `json:"bytes_total"`
	Uploaded  int64          `json:"bytes_uploaded"`
	Estimated bool           `json:"estimated,omitempty"`
	Speed     TransferSpeed  `json:"speed"`
}

func (p AgentBackupProgress) Operation() OperationProgress {
	return OperationProgress{
		Phase: p.Phase, Job: p.Job, Done: p.Done, Total: p.Total, Estimated: p.Estimated,
		Stats: model.Stats{Files: p.Files, ProcessedBytes: p.Done, UploadedBytes: p.Uploaded},
	}
}

func observeDaemonBackup(ctx context.Context, cache string, state *daemonState, journal *runLog) context.Context {
	var rate TransferRate
	var lastWrite time.Time
	var writeFailed bool
	return WithOperationProgress(ctx, func(p OperationProgress) {
		now := time.Now()
		rate.Update(p, now)
		previous := state.BackupProgress
		if previous == nil || p.Phase != previous.Phase || p.Job != previous.Job || now.Sub(lastWrite) >= time.Second {
			lastWrite = now
			done := p.Done
			if p.Phase == PhaseSaved {
				done = p.Stats.ProcessedBytes
			}
			state.BackupProgress = &AgentBackupProgress{
				Phase: p.Phase, Job: p.Job, Files: p.Stats.Files, Done: done, Total: p.Total,
				Uploaded: p.Stats.UploadedBytes, Estimated: p.Estimated, Speed: rate.Speed(),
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
