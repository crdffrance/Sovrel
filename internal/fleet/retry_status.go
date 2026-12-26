package fleet

import "time"

// An aggregate for one scheduled task only. Never send local paths or
// provider messages, including messages read back from local state.
type RetryStatus struct {
	Task, Reason string
	Attempts     int
	Since, Next  time.Time
}

func (r *RetryStatus) Valid() bool {
	if r == nil {
		return true
	}
	if r.Task != "backup" && r.Task != "verify" && r.Task != "prune" || r.Attempts < 1 || r.Attempts > 1000000 || r.Since.IsZero() || r.Next.Before(r.Since) {
		return false
	}
	switch r.Reason {
	case "destination", "header", "vault", "source", "network", "timeout", "dns", "denied", "space", "quota", "readonly", "certificate", "missing", "sql-exit", "io":
		return true
	}
	return false
}
