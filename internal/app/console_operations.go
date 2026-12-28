package app

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/store"
)

func (s *daemonState) beginReport(base, path string, c Config, task string, at time.Time, count int, request int64) {
	s.traceJobs = nil
	s.terminal = cliTarget{}
	s.ActiveRun = nil
	a, err := readConnection(base)
	if err != nil {
		if os.IsNotExist(err) && task == "backup" {
			s.terminal = cliTarget{base: base, task: task, at: at, late: func() cliTarget {
				if checkSystemAgentPlanAccess(base, path) != nil {
					return cliTarget{}
				}
				var active daemonState
				active.beginReport(base, path, c, task, at, count, request)
				return active.terminal
			}}
		}
		return
	}
	for _, plan := range a.Plans {
		p, e := PlanConfigPath(base, plan)
		if e != nil || p != path {
			continue
		}
		l := catalog(base, plan, c, a)
		if l == nil {
			return
		}
		s.traceJobs = map[string]string{}
		for i, j := range c.Jobs {
			s.traceJobs[j.Name] = l.Jobs[i].ID
		}
		if task != "backup" {
			count = 0
		}
		s.terminal = cliTarget{tables: controls(base, a).Tables, base: base, owner: a.ID, plan: plan, at: at, task: task, jobs: s.traceJobs}
		s.ActiveRun = &fleet.Run{Task: task, At: at.UTC(), Total: count, Number: request}
		if task == "backup" {
			m := &fleet.RunMetrics{Version: Version, Storage: consoleStorage(c.Repository)}
			if m.Valid() {
				s.ActiveRun.Metrics = m
			}
		}
		s.ActiveRun.Add(at, "start", "", 0)
		return
	}
}

func faultCode(e error) string {
	var dns *net.DNSError
	var cert x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	var exit *exec.ExitError
	switch {
	case errors.Is(e, syscall.ENOSPC):
		return "space"
	case errors.Is(e, syscall.EDQUOT):
		return "quota"
	case errors.Is(e, syscall.EROFS):
		return "readonly"
	case errors.Is(e, context.DeadlineExceeded), errors.Is(e, os.ErrDeadlineExceeded):
		return "timeout"
	case errors.As(e, &dns):
		return "dns"
	case errors.As(e, &cert), errors.As(e, &invalid), errors.As(e, &host):
		return "certificate"
	case errors.As(e, &exit):
		return "sql-exit"
	case errors.Is(e, os.ErrPermission):
		return "denied"
	case errors.Is(e, os.ErrNotExist):
		return "missing"
	case errors.Is(e, ErrRepositoryBusy):
		return "busy"
	case errors.Is(e, context.Canceled):
		return "interrupted"
	case store.Transient(e):
		return "network"
	}
	return "io"
}
func (s *daemonState) traceProgress(p OperationProgress, now time.Time) {
	r := s.ActiveRun
	if r == nil {
		return
	}
	id := s.traceJobs[p.Job]
	if p.consoleCode != "" {
		r.Add(now, p.consoleCode, id, p.consoleCount)
		if p.consoleFailure {
			r.Finished++
		}
		return
	}
	if p.consoleTotal > 0 {
		r.Total = p.consoleTotal
	}
	if prior := s.BackupProgress; prior != nil && prior.Job == p.Job && prior.Phase == p.Phase && p.Phase != PhaseSaved {
		return
	}
	switch p.Phase {
	case PhaseConnect:
		r.Add(now, "connect", "", 0)
	case PhasePrepare:
		r.Add(now, "prepare", id, 0)
	case PhaseBackup:
		r.Add(now, "transfer", id, p.Total)
	case PhaseCommit:
		r.Add(now, "commit", id, 0)
	case PhaseSaved:
		r.Finished++
		if r.Metrics != nil {
			// Previous progress snapshots may still be read by the console publisher.
			m := *r.Metrics
			m.Hits += p.Stats.CacheHitFiles
			m.Reads += p.Stats.SourceReadFiles
			m.Metadata += p.Stats.MetadataBytes
			r.Metrics = &m
		}
		r.Bytes += p.Stats.ProcessedBytes
		r.Uploaded += p.Stats.UploadedBytes
		r.Saved += max(0, p.Stats.SavedBytes)
		r.Reused += max(0, p.Stats.ReusedBytes)
		r.Add(now, "saved", id, p.Stats.ProcessedBytes)
		if n := p.Snapshot.SkippedLockedFiles; n > 0 {
			r.Add(now, "locked", id, n)
		}
		if n := p.Snapshot.SkippedSourceEntries; n > 0 {
			r.Add(now, "skipped", id, n)
		}
		if p.Snapshot.ChangeAlert != "" {
			r.Add(now, "changes", id, 0)
		}
	case PhaseRestore:
		r.Add(now, "restore", s.Live.Source, 0)
	case PhaseRestoreCheck:
		r.Add(now, "destination", s.Live.Source, 0)
	case PhaseRetention:
		r.Add(now, "retention", "", 0)
	case PhaseVerify:
		r.Add(now, "verify", "", 0)
	case PhaseCleanup:
		r.Add(now, "prune", "", 0)
	}
}
func observation(ctx context.Context, job, code string, count int64, failed bool) {
	reportOperation(ctx, OperationProgress{Job: job, consoleCode: code, consoleCount: count, consoleFailure: failed})
}
func isSQLJob(c Config, name string) bool {
	for _, j := range c.Jobs {
		if j.Name == name {
			return j.Database != nil
		}
	}
	return false
}
func checkKind(kind string) string {
	switch kind {
	case "Full restore":
		return "full"
	case "Full restore + SQL drill":
		return "sql"
	case "complete file":
		return "sample"
	case "sampled chunk":
		return "chunk"
	}
	return ""
}
func operationalStatus(base string, a connection, c Config, l *fleet.LiveStatus, s daemonState) *fleet.Operations {
	g := controls(base, a)
	o := &fleet.Operations{Retry: s.retryStatus(), Terminal: true, Discovery: g.Discovery, Protection: g.Protection, Locked: s.SkippedLockedFiles, Skipped: s.SkippedSourceEntries}
	if s.Running != "" {
		o.Run = s.ActiveRun
	}
	observerDetails(base, a, c, l, s, o)
	if g.Discovery {
		o.Detected = discoverServices()
		o.MySQLProcesses = localMySQLCount()
		if o.MySQLProcesses > 0 && !slices.Contains(o.Detected, "mysql") {
			o.Detected = append(o.Detected, "mysql")
		}
	}
	var tests []DrillResult
	if readSummary(c, "restore-tests", &tests) == nil {
		seen := map[string]bool{}
		for _, d := range tests {
			kind := checkKind(d.Kind)
			if kind == "sql" && !isSQLJob(c, d.Job) {
				kind = "full"
			}
			if kind == "" || d.At.IsZero() {
				continue
			}
			for i, j := range c.Jobs {
				if d.Job != j.Name {
					continue
				}
				id := l.Jobs[i].ID
				if seen[id+kind] || len(o.Checks) >= 64 {
					continue
				}
				seen[id+kind] = true
				point := ""
				if validSnapshotID(d.Snapshot) {
					point = d.Snapshot
				}
				o.Checks = append(o.Checks, fleet.Check{Point: point, Job: id, Kind: kind, At: d.At.UTC(), DurationMS: drillMillis(d.Duration)})
			}
		}
	}
	return o
}

// Opt-in hints only. No shell, service socket, credential or directory listing.
func discoverServices() []string {
	var found []string
	for _, probe := range []struct{ name, marker string }{
		{"nginx", "/etc/nginx/nginx.conf"}, {"apache", "/etc/apache2/apache2.conf"}, {"httpd", "/etc/httpd/conf/httpd.conf"}, {"mysql", "/var/lib/mysql"}, {"postgresql", "/var/lib/postgresql"}, {"postgres", "/var/lib/pgsql"}, {"redis", "/var/lib/redis"}, {"mongodb", "/var/lib/mongodb"}, {"docker", "/var/lib/docker/volumes"}, {"wordpress", "/var/www/html/wp-config.php"}, {"tls", "/etc/letsencrypt/live"}, {"www", "/var/www"},
	} {
		if _, e := os.Lstat(probe.marker); e == nil {
			found = append(found, probe.name)
		}
	}
	return found
}

// Timed pins only extend local retention. No remote removal or editing of
// the YAML. Both writing and reading happen under the repository lease.
func maintenancePins(c Config, now time.Time) (map[string]time.Time, error) {
	pins := map[string]time.Time{}
	if err := readSummary(c, "maintenance-pins", &pins); err != nil || pins == nil {
		return nil, errPolicy
	}
	for id, until := range pins {
		if !validSnapshotID(id) {
			return nil, errPolicy
		}
		if !until.After(now) {
			delete(pins, id)
		}
	}
	return pins, nil
}
func protectPoint(c Config, id string, now time.Time) error {
	pins, err := maintenancePins(c, now)
	if err != nil || !validSnapshotID(id) || len(pins) >= 4096 {
		return errPolicy
	}
	until := now.Add(24 * time.Hour)
	if until.After(pins[id]) {
		pins[id] = until.UTC()
	}
	return writeSummary(c, "maintenance-pins", pins)
}

func (s *daemonState) trimConsoleRecords() {
	// Preserve summary outcomes even when many large jobs complete offline.
	size := 0
	for i := len(s.ConsoleEvents) - 1; i >= 0; i-- {
		b, _ := json.Marshal(s.ConsoleEvents[i])
		size += len(b)
		if size > 420*1024 {
			s.ConsoleEvents[i].Trace = nil
		}
	}
}
func checkNewPoints(ctx context.Context, c Config, targets map[string]bool, verify func(func(maint.RestoreTestResult)) error) error {
	if len(targets) == 0 {
		return errPolicy
	}
	observation(ctx, "", "inspection", 0, false)
	err := verify(func(result maint.RestoreTestResult) {
		if !targets[result.Snapshot] {
			return
		}
		if result.Skipped {
			observation(ctx, result.Job, "empty", 0, false)
			return
		}
		kind := "complete file"
		if result.Partial {
			kind = "sampled chunk"
		}
		recordDrill(c, result.Snapshot, result.Job, kind, 0)
		observation(ctx, result.Job, checkKind(kind), result.Bytes, false)
		delete(targets, result.Snapshot)
	})
	if err != nil {
		return err
	}
	if len(targets) > 0 {
		observation(ctx, "", "unchecked", int64(len(targets)), false)
		return errors.New("no usable restore sample for one or more maintenance snapshots")
	}
	return nil
}
