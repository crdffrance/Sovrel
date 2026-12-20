package app

import "time"

const transferIdleTimeout = 5 * time.Second

// TransferSpeed is a recent processing rate. The timestamp lets a reader
// discard old rates, including when the backup runs in another process.
type TransferSpeed struct {
	FilesPerSecond float64   `json:"files_per_second,omitempty"`
	BytesPerSecond float64   `json:"bytes_per_second"`
	LastAdvance    time.Time `json:"last_advance"`
}

func (s TransferSpeed) At(now time.Time) float64 {
	if age := now.Sub(s.LastAdvance); age < 0 || age >= transferIdleTimeout {
		return 0
	}
	return s.BytesPerSecond
}

type TransferRate struct {
	phase                         OperationPhase
	job                           string
	lastSample                    time.Time
	latest, sampled, sampledFiles int64
	speed                         TransferSpeed
}

func (m *TransferRate) Speed() TransferSpeed { return m.speed }

func (m *TransferRate) Update(p OperationProgress, now time.Time) {
	var done int64
	switch p.Phase {
	case PhaseBackup:
		done = p.Done
	case PhaseRestore:
		done = p.BytesDone
	default:
		*m = TransferRate{}
		return
	}
	if p.Phase != m.phase || p.Job != m.job || done < m.latest {
		*m = TransferRate{phase: p.Phase, job: p.Job, lastSample: now, latest: done, sampled: done, sampledFiles: p.Stats.Files}
		return
	}
	if done > m.latest {
		m.latest, m.speed.LastAdvance = done, now
	}
	elapsed := now.Sub(m.lastSample)
	if elapsed >= time.Second && done > m.sampled {
		if p.Phase == PhaseBackup {
			m.speed.FilesPerSecond = float64(max(0, p.Stats.Files-m.sampledFiles)) / elapsed.Seconds()
			m.sampledFiles = p.Stats.Files
		}
		rate := float64(done-m.sampled) / elapsed.Seconds()
		if m.speed.BytesPerSecond == 0 || elapsed >= transferIdleTimeout {
			m.speed.BytesPerSecond = rate
		} else {
			m.speed.BytesPerSecond += (rate - m.speed.BytesPerSecond) / 3
		}
		m.sampled, m.lastSample = done, now
	}
}
