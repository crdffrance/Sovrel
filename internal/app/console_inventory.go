package app

import (
	"encoding/json"
	"slices"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func consoleKind(j model.Job) string {
	switch {
	case j.Database != nil:
		switch j.Database.Engine {
		case "mysql", "mariadb", "postgresql":
			return j.Database.Engine
		}
		return "other"
	case j.Capture != nil:
		return "capture"
	default:
		return "files"
	}
}

func consoleStorage(c store.Config) string {
	switch {
	case c.SMB != nil:
		return "SMB"
	case c.Remote != nil:
		return "remote"
	case c.LocalPath != "":
		return "local"
	case c.Bucket != "":
		return "S3"
	default:
		return ""
	}
}

func consoleInventory(c Config) *fleet.Inventory {
	i := &fleet.Inventory{Storage: consoleStorage(c.Repository), LockMode: c.Repository.ObjectLockMode, LockDays: c.Repository.ObjectLockDays, Days: c.RetentionDays, Pinned: len(c.PinnedSnapshots), Hold: c.CleanupPaused, Drill: c.RestoreDrill}
	if !c.encryptionDefaulted && c.Encryption != "" {
		i.ConfiguredCipher, _ = vault.NormalizeEncryption(c.Encryption)
	}
	if c.Replica != nil {
		i.Replica = consoleStorage(*c.Replica)
		i.ReplicaLockMode = c.Replica.ObjectLockMode
		i.ReplicaLockDays = c.Replica.ObjectLockDays
	}
	if c.Retention != nil {
		i.Daily, i.Weekly, i.Monthly = c.Retention.Daily, c.Retention.Weekly, c.Retention.Monthly
	}
	for _, j := range c.Jobs {
		if j.KeepForever {
			i.Forever++
		}
		switch consoleKind(j) {
		case "files":
			i.Files += max(1, len(j.Roots))
		case "mysql":
			i.MySQL++
		case "mariadb":
			i.MariaDB++
		case "postgresql":
			i.PostgreSQL++
		case "capture":
			i.Captures++
		}
	}
	if alerts, err := pendingAlerts(c); err == nil {
		i.Alerts = len(alerts)
	} else {
		i.Alerts = -1
	}
	var tests []DrillResult
	if readSummary(c, "restore-tests", &tests) == nil && len(tests) > 0 {
		i.LastDrill = tests[0].At
	}
	_ = readSummary(c, "replica-test", &i.LastReplicaTest)
	return i
}

func (s *daemonState) recordConsolePoint(p OperationProgress) {
	snap, st := p.Snapshot, p.Stats
	if !validSnapshotID(snap.ID) || snap.Created.IsZero() {
		return
	}
	s.cyclePointCount++
	if len(s.cyclePoints) >= fleet.MaxPoints {
		return
	}
	s.cyclePoints = append(s.cyclePoints, fleet.Point{Source: s.traceJobs[p.Job], ID: snap.ID, Kind: p.sourceKind, Created: snap.Created.UTC(), Files: st.Files, Bytes: st.ProcessedBytes, Uploaded: st.UploadedBytes, Reused: st.ReusedBytes, Saved: max(0, st.SavedBytes), Skipped: snap.OmittedEntries(), Alert: snap.ChangeAlert != ""})
}

// Never let detailed history crowd out heartbeats or mutate the local history.
func boundConsoleReport(r *fleet.Report) {
	if raw, err := json.Marshal(r); err == nil && len(raw) <= 1<<20 {
		return
	}
	for n := range r.Plans {
		p := &r.Plans[n]
		p.Events = slices.Clone(p.Events)
		for j := range p.Events {
			p.Events[j].Points = nil
			p.Events[j].Trace = nil
		}
	}
}
