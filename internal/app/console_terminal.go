package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
)

type terminalKey struct{}
type cliTarget struct {
	late                    func() cliTarget
	tables                  bool
	base, plan, owner, task string
	at                      time.Time
	jobs                    map[string]string
}
type cliFeed struct {
	target cliTarget
	queue  chan fleet.TerminalLine
	done   chan struct{}
	sent   chan struct{}
	mu     sync.Mutex
	seq    int64
	ended  bool
	last   time.Time
}

func attachCLI(ctx context.Context) *cliFeed {
	t, ok := ctx.Value(terminalKey{}).(cliTarget)
	if !ok || t.late == nil && (t.owner == "" || t.plan == "") {
		return nil
	}
	f := &cliFeed{target: t, queue: make(chan fleet.TerminalLine, 192), done: make(chan struct{}), sent: make(chan struct{})}
	f.emit("INFO", t.task, "")
	// A scheduled task releases its own context immediately on return.
	// Let the sender drain its final batch under its separate network deadline.
	go func() { defer close(f.sent); f.send(context.WithoutCancel(ctx)) }()
	return f
}
func (f *cliFeed) emit(level, code, job string, values ...string) {
	f.emitLine(level, code, job, "", values...)
}
func (f *cliFeed) emitLine(level, code, job, table string, values ...string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended || f.target.late != nil {
		return
	}
	now := time.Now()
	l := fleet.TerminalLine{Seq: f.seq + 1, At: now.UTC(), Level: level, Code: code, Elapsed: max(0, int64(now.Sub(f.target.at).Seconds())), Job: f.target.jobs[job], Values: values}
	if f.target.tables && l.Job != "" && fleet.ValidTableName(table) {
		l.Table = table
	}
	if !l.Valid() {
		return
	}
	f.seq++
	// Never wait on the network, even during a very large SQL export.
	select {
	case f.queue <- l:
	default:
		select {
		case <-f.queue:
		default:
		}
		select {
		case f.queue <- l:
		default:
		}
	}
}
func (f *cliFeed) finish(err error) {
	if f == nil {
		return
	}
	var partial PartialBackupError
	var restored maint.PartialRestoreError
	if errors.As(err, &restored) {
		f.emit("WARN", "restore-partial", "", fmt.Sprint(restored.OmittedLinks+restored.OmittedMetadata))
	} else if errors.As(err, &partial) {
		f.emit("WARN", "partial", "", fmt.Sprint(partial.OmittedEntries()))
	} else if err != nil {
		f.emit("ERRO", "error", "", faultCode(err))
	} else {
		f.emit("INFO", "complete", "")
	}
	f.mu.Lock()
	f.ended = true
	close(f.done)
	f.mu.Unlock()
}

// Match the original runLog call site before interpolation. Never forward a
// path, error string, table/database name, command, credential or arbitrary
// stderr, even if it happens to contain something that looks like a number.
func (f *cliFeed) capture(level, format string, a ...any) {
	if f == nil || level == "DEBU" {
		return
	}
	value := func(i int) string {
		if i >= len(a) {
			return ""
		}
		return fmt.Sprint(a[i])
	}
	job := func() string {
		if len(a) == 0 {
			return ""
		}
		s, _ := a[0].(string)
		return s
	}
	switch format {
	case "Backing up %d selected source%s.":
		f.emit(level, "selected", "", value(0))
	case "Restore test skipped for %q. No nonempty files.":
		f.emit(level, "empty", job())
	case "Restore test passed for %q (%s, %d bytes, snapshot %s).":
		f.emit(level, "checked", job(), value(2))
	case "Starting isolated full restore drill...":
		f.emit(level, "drill", "")
	case "Restore drill passed for %q in %s (snapshot %s).":
		f.emit(level, "drilled", job(), value(1))
	case "Size estimate unavailable: %v":
		f.emit(level, "estimate", "")
	case "Checking repository access and backup lock...":
		f.emit(level, "access", "")
	case "Quiet backup active. Using one worker and pacing source chunks at 16 MiB/s.":
		f.emit(level, "quiet", "")
	case "Preparing cache and backing up %s...":
		f.emit(level, "prepare", job())
	case "Indexing sources for %s...":
		f.emit(level, "scan", job())
	case "Index complete: %d file%s, about %s.":
		f.emit(level, "indexed", "", value(0), value(2))
	case "Preparing database backup %s...":
		f.emit(level, "sql", job())
	case "Previous SQL backup for %s: %s in %s. Using this size as an estimate.":
		f.emit(level, "sql-estimate", job(), value(1), value(2))
	case "Exporting %s table %q...":
		f.emitLine(level, "sql-table", job(), value(1))
	case "Exported %s table %q in %s (~%s).":
		f.emitLine(level, "sql-tabledone", job(), value(1), value(2), value(3))
	case "Exporting database %q with a global SQL read lock.":
		f.emit(level, "sql-start", "")
	case "Exporting database %q without a global SQL read lock. MyISAM and MEMORY tables may contain data from different instants.":
		f.emit(level, "sql-unlocked", "")
	case "Encrypted SQL staging file for %s: %s on disk.":
		f.emit(level, "sql-stage", job(), value(1))
	case "Database export complete for %s in %s (%s, %s).":
		f.emit(level, "sql-done", job(), value(1), value(2), value(3))
	case "SQL data for %s: %s processed, %s reused, %s new, %s saved by compression.":
		f.emit(level, "sql-data", job(), value(1), value(2), value(3), value(4))
	case "Repository uploads for %s took %s (%s content, %s metadata, %s active rate).":
		f.emit(level, "sql-upload", job(), value(1), value(2), value(3), value(4))
	case backupFinishedLog:
		f.emit(level, "processed", job(), value(1), value(2), value(4))
	case "Snapshot saved: %s (%d file%s, %s read, %s reused, %s uploaded, %s verified).":
		f.emit(level, "snapshot", "", value(1), value(3), value(4), value(5), value(6))
	case "Snapshot %s is partial. Omitted source entries: %d.":
		f.emit(level, "omitted", "", value(1))
	case "Backup %s stopped: %v":
		if len(a) == 2 {
			if e, ok := a[1].(error); ok {
				f.emit(level, "stopped", job(), faultCode(e))
			}
		}
	case "Backup completed successfully. Run verify and prune separately.":
		f.emit(level, "finished", "")
	case "%s: %d%% (%d/%d %s)":
		code := "verify-progress"
		if f.target.task == "restore" {
			code = "restore-count"
		}
		f.emit(level, code, "", value(1)+"%", value(2), value(3))
	default:
		if level == "WARN" && format != "%v" {
			f.emit(level, "warning", "")
		}
	}
}

// Render the live CLI counters on their own cadence. Redirected local stderr
// retains its 30 s throttle and SQL table names never enter the feed.
func (f *cliFeed) progress(p *backupProgress, st model.Stats) {
	if f == nil {
		return
	}
	now := time.Now()
	if now.Sub(f.last) < 250*time.Millisecond {
		return
	}
	f.last = now
	n, total := st.ProcessedBytes, p.bytes
	pct := func() string {
		if total <= 0 || n > total {
			return "--"
		}
		return strconv.Itoa(min(99, int(100*float64(n)/float64(total)))) + "%"
	}
	if m := p.sql; m != nil && !m.start.IsZero() {
		code := "sql-progress"
		n = m.bytes.Load()
		st.SQLExportedBytes = n
		if !m.end.IsZero() {
			code = "sql-process"
			total, n = n, st.ProcessedBytes
		}
		f.emit("INFO", code, p.job, pct(), readableBytes(n), sqlRate(n, now.Sub(m.start)), readableBytes(st.UploadedBytes), sqlRate(st.UploadedBytes, st.UploadTime), readableBytes(st.ReusedBytes), readableBytes(st.SavedBytes), readableBytes(st.SQLQueuedBytes()))
		return
	}
	size := "--"
	if total > 0 {
		size = readableBytes(total)
		if p.approx {
			size = "~" + size
		}
	}
	projection := p.project(st, now)
	n, total = projection.Done, projection.Total
	if projection.ByFiles && st.FileSize > 0 {
		total = 0
	}
	f.emit("INFO", "progress", p.job, pct(), readableBytes(st.ProcessedBytes), size, fmt.Sprint(st.Files), readableBytes(st.UploadedBytes), sqlRate(st.UploadedBytes, max(time.Second, now.Sub(p.start))))
}

func (f *cliFeed) awaitPairing(ctx context.Context) bool {
	if f.target.late == nil {
		return true
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-f.done:
			return false
		case <-ticker.C:
		}
		if _, err := os.Lstat(f.target.base + ".connection"); os.IsNotExist(err) {
			continue
		}
		t := f.target.late()
		if t.owner == "" || t.plan == "" {
			return false
		}
		f.mu.Lock()
		// task and at are immutable and may be in use by progress callbacks.
		f.target.owner, f.target.plan, f.target.jobs = t.owner, t.plan, t.jobs
		f.target.late = nil
		f.mu.Unlock()
		f.emit("INFO", t.task, "")
		return true
	}
}

// Acknowledge only after the authenticated console accepts the batch.
// Keep replay in RAM. The server's existing five-minute limit also applies
// to retries, and raw stdout, paths and credentials never enter the buffer.
type terminalReplay []fleet.TerminalLine

func (q *terminalReplay) collect(in <-chan fleet.TerminalLine, now time.Time) {
	for n := len(in); n > 0; n-- {
		select {
		case line := <-in:
			*q = append(*q, line)
		default:
		}
	}
	if n := len(*q) - 192; n > 0 {
		*q = (*q)[n:]
	}
	for len(*q) > 0 && (*q)[0].At.Before(now.Add(-5*time.Minute)) {
		*q = (*q)[1:]
	}
}
func (q terminalReplay) batch(t cliTarget, shareTables bool) fleet.TerminalBatch {
	if !shareTables {
		for i := range q {
			q[i].Table = ""
		}
	}
	return fleet.TerminalBatch{Plan: t.plan, Run: t.at.UTC(), Lines: q[:min(48, len(q))]}
}

func (f *cliFeed) send(ctx context.Context) {
	if !f.awaitPairing(ctx) {
		return
	}
	var client *http.Client
	var endpoint string
	var cert []byte
	var identityAt, retryAt time.Time
	var pending terminalReplay
	var delay time.Duration
	defer func() {
		if client != nil {
			client.CloseIdleConnections()
		}
	}()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		end := false
		select {
		case <-ctx.Done():
			return
		case <-f.done:
			end = true
		case <-tick.C:
		}
		pending.collect(f.queue, time.Now())
		if len(pending) == 0 {
			if end {
				return
			}
			continue
		}
		if !end && time.Now().Before(retryAt) {
			continue
		}
		a, err := readConnection(f.target.base)
		if err != nil || a.ID != f.target.owner || !slices.Contains(a.Plans, f.target.plan) {
			return
		}
		if client == nil || !bytes.Equal(cert, a.Certificate) || time.Since(identityAt) > time.Minute {
			if client != nil {
				client.CloseIdleConnections()
			}
			client = nil
			u, err := a.serverURL()
			if err != nil {
				return
			}
			identity, err := a.clientIdentity()
			if err != nil {
				return
			}
			dial, cancel := context.WithTimeout(ctx, 2*time.Second)
			cfg, err := fleet.Pinned(dial, u.Host, a.Pin)
			cancel()
			if err != nil {
				if end {
					return
				}
				delay = min(10*time.Second, max(time.Second, 2*delay))
				retryAt = time.Now().Add(delay)
				continue
			}
			cfg.Certificates = append(cfg.Certificates, identity)
			u.Path = "/v1/terminal"
			endpoint = u.String()
			client = &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errPolicy }, Transport: &http.Transport{TLSClientConfig: cfg, MaxResponseHeaderBytes: 4096, MaxConnsPerHost: 1, IdleConnTimeout: 10 * time.Second}}
			cert, identityAt = a.Certificate, time.Now()
		}
		batch := pending.batch(f.target, f.target.tables && controls(f.target.base, a).Tables)
		if !batch.Valid(time.Now()) {
			pending = pending[1:]
			continue
		}
		if postTerminal(ctx, client, endpoint, batch) {
			pending = pending[len(batch.Lines):]
			delay = 0
			retryAt = time.Time{}
			if end && len(pending) == 0 && len(f.queue) == 0 {
				return
			}
			continue
		}
		// Never disable monitoring for the rest of the run after a failed
		// POST. Pairing may precede the first authorized plan heartbeat.
		if end {
			return
		}
		delay = min(10*time.Second, max(time.Second, 2*delay))
		retryAt = time.Now().Add(delay)
	}
}
func postTerminal(ctx context.Context, client *http.Client, endpoint string, batch fleet.TerminalBatch) bool {
	raw, err := json.Marshal(batch)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(raw))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 256))
	return resp.StatusCode == http.StatusNoContent
}
