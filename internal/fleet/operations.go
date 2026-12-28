package fleet

import (
	"regexp"
	"strings"
	"time"
)

// Forecast counts logical bytes or files. An unknown total or ETA is zero.
type Forecast struct {
	Done, Total, NewBytes, ETASeconds int64
	Overall, ByFiles                  bool
}

// FileMetrics contains only counters for the current file job. A zero
// disk sample means the cache device was idle or could not be measured.
type FileMetrics struct {
	S3IndexMS                                                                 int64 `json:",omitempty"`
	DiscardedBytes                                                            int64 `json:",omitempty"`
	WithheldBytes                                                             int64 `json:",omitempty"`
	EstimatedFiles                                                            int64 `json:",omitempty"`
	CurrentBytes                                                              int64 `json:",omitempty"`
	CurrentSize                                                               int64 `json:",omitempty"`
	FileETA                                                                   int64 `json:",omitempty"`
	PendingBytes                                                              int64 `json:",omitempty"`
	CheckedBytes                                                              int64 `json:",omitempty"`
	WaitingSeconds                                                            int64 `json:",omitempty"`
	MemoryPressure                                                            bool  `json:",omitempty"`
	IOPressure                                                                bool  `json:",omitempty"`
	NetworkBackoff                                                            bool  `json:",omitempty"`
	CacheHitFiles, SourceReadFiles, ReadBytes, MetadataBytes, DiskBusyPercent int64
}

func (m *FileMetrics) Valid() bool {
	return m == nil || m.WithheldBytes >= 0 && m.S3IndexMS >= 0 && m.S3IndexMS <= 3600000 && m.DiscardedBytes >= m.WithheldBytes && m.DiscardedBytes <= m.ReadBytes && min(m.CacheHitFiles, m.SourceReadFiles, m.ReadBytes, m.MetadataBytes, m.DiskBusyPercent) >= 0 && m.DiskBusyPercent <= 100 &&
		min(m.EstimatedFiles, m.CurrentBytes, m.CurrentSize, m.FileETA, m.PendingBytes, m.CheckedBytes, m.WaitingSeconds) >= 0 &&
		m.CurrentBytes <= m.CurrentSize && m.FileETA <= 365*86400 && (m.FileETA == 0 || m.CurrentBytes < m.CurrentSize)
}

// Agent telemetry is a closed set of codes and counters. No unrestricted log text.
type Operations struct {
	Retry                      *RetryStatus      `json:",omitempty"`
	MySQLProcesses             int               `json:",omitempty"`
	Forecast                   *Forecast         `json:",omitempty"`
	FileMetrics                *FileMetrics      `json:",omitempty"`
	Labels                     map[string]string `json:",omitempty"`
	UTCOffset, NewOffset       int
	Transition                 int64     `json:",omitempty"`
	CertificateEnd             time.Time `json:",omitzero"`
	FreeMiB                    *int64    `json:",omitempty"`
	DaysLeft                   int64     `json:",omitempty"`
	Reused, Saved, SQLExported int64
	Terminal                   bool     `json:",omitempty"`
	Run                        *Run     `json:",omitempty"`
	Checks                     []Check  `json:",omitempty"`
	Detected                   []string `json:",omitempty"`
	Discovery, Protection      bool
	Locked, Skipped            int64
}
type Check struct {
	Point      string `json:",omitempty"`
	Job, Kind  string
	At         time.Time
	DurationMS int64
}

// RunMetrics is a summary of committed jobs, never a current heartbeat
// projected backwards onto older backups.
type RunMetrics struct {
	Version               string
	Storage               string
	Hits, Reads, Metadata int64
}

func (s *RunMetrics) Valid() bool {
	if s == nil {
		return true
	}
	switch s.Storage {
	case "local", "S3", "SMB", "remote", "":
	default:
		return false
	}
	return min(s.Hits, s.Reads, s.Metadata) >= 0 && len(s.Version) <= 80 && versionLabel.MatchString(s.Version)
}

var versionLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,79}$`)

type Run struct {
	Metrics         *RunMetrics `json:",omitempty"`
	Selected        []string    `json:",omitempty"`
	Reused, Saved   int64
	At              time.Time
	Task            string
	Number          int64 `json:",omitempty"`
	Total, Finished int
	Bytes, Uploaded int64
	Lines           []Line
	Truncated       bool `json:",omitempty"`
}
type Line struct {
	At    time.Time
	Code  string
	Job   string `json:",omitempty"`
	Count int64  `json:",omitempty"`
}

const MaxLines = 192

func (r *Run) Add(at time.Time, code, job string, count int64) {
	if r == nil {
		return
	}
	if len(r.Lines) >= MaxLines {
		r.Lines = r.Lines[1:]
		r.Truncated = true
	}
	r.Lines = append(r.Lines, Line{at.UTC(), code, job, count})
}

var displayName = regexp.MustCompile("^[\\p{L}\\p{N}][\\p{L}\\p{N} _()-]{0,39}$")

func DisplayName(v string) bool { return displayName.MatchString(v) && strings.TrimSpace(v) == v }
func JobID(s string) bool       { return len(s) == 32 && strings.Trim(s, "0123456789abcdef") == "" }
func ValidTask(task string) bool {
	switch task {
	case "backup", "restore", "prune", "verify", "dry-run", "status", "preview", "snapshots", "search":
		return true
	}
	return false
}

func (r *Run) Valid() bool {
	if r == nil {
		return true
	}
	if !r.Metrics.Valid() || r.At.IsZero() || len(r.Lines) > MaxLines || r.Total < 0 || r.Finished < 0 || r.Bytes < 0 || r.Uploaded < 0 {
		return false
	}
	if len(r.Selected) > MaxJobs || r.Reused < 0 || r.Saved < 0 {
		return false
	}
	for _, id := range r.Selected {
		if !JobID(id) {
			return false
		}
	}
	if !ValidTask(r.Task) {
		return false
	}
	for _, line := range r.Lines {
		if line.Job != "" && !JobID(line.Job) || line.Count < 0 || line.At.IsZero() {
			return false
		}
		switch line.Code {
		case "start", "restore", "destination", "retention", "connect", "prepare", "transfer", "commit", "saved", "locked", "skipped", "changes", "io", "denied", "missing", "busy", "network", "timeout", "space", "readonly", "dns", "certificate", "sql-exit", "quota", "failed", "interrupted", "partial", "complete", "verify", "sample", "chunk", "full", "sql", "empty", "protected", "prune", "unchecked", "inspection", "hold-failed", "estimate":
		default:
			return false
		}
	}
	return true
}

// A maintenance request is an exact subset of existing local jobs. Empty
// lists can never be interpreted as a full-plan request.
func (l *LiveStatus) AcceptsStart(job string, jobs []string, check, hold bool) bool {
	if l == nil || !l.Immediate || l.Grant == "" {
		return false
	}
	if jobs == nil {
		return !check && !hold && l.Accepts(job, false)
	}
	if l.Ops == nil || len(jobs) == 0 || len(jobs) > MaxJobs || job != "" || hold && !l.Ops.Protection {
		return false
	}
	seen := map[string]bool{}
	for _, id := range jobs {
		if id == "" || seen[id] || !l.Accepts(id, false) {
			return false
		}
		seen[id] = true
	}
	return true
}
