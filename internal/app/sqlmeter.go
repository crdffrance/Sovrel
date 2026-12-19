package app

import (
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// stdout and verbose stderr are independent pipes. The byte boundaries
// between tables are estimates. No SQL payload is inspected or logged.
// State other than bytes is protected by runLog.mu.
type sqlMeter struct {
	job                    string
	log                    *runLog
	bytes, staged          atomic.Int64
	start, tableStart, end time.Time
	table                  string
	offset                 int64
	latest                 model.Stats
}

func (m *sqlMeter) begin() {
	m.log.mu.Lock()
	defer m.log.mu.Unlock()
	m.start = time.Now()
	if m.log.progress != nil {
		m.log.progress.last = time.Time{}
	}
}

func (m *sqlMeter) add(n int) {
	// Also update during capture when the repository reader is behind or
	// deliberately deferred. Avoid a mutex and clock read on every write.
	total := m.bytes.Add(int64(n))
	if total>>20 == (total-int64(n))>>20 {
		return
	}
	m.log.mu.Lock()
	p := m.log.progress
	if p == nil || m.start.IsZero() {
		m.log.mu.Unlock()
		return
	}
	st := m.latest
	st.SQLExportedBytes = total
	p.update(st)
	m.log.mu.Unlock()
	if p.notify != nil {
		p.notify(st)
	}
}

func (m *sqlMeter) finishTable(now time.Time, n int64) {
	if m.table != "" {
		m.log.writeLocked("INFO", cyan, "Exported %s table %q in %s (~%s).", m.job, m.table, now.Sub(m.tableStart).Round(time.Millisecond), readableBytes(n-m.offset))
	}
}
func (m *sqlMeter) next(name string) {
	m.log.mu.Lock()
	defer m.log.mu.Unlock()
	now, n := time.Now(), m.bytes.Load()
	m.finishTable(now, n)
	m.table, m.tableStart, m.offset = name, now, n
	m.log.writeLocked("INFO", cyan, "Exporting %s table %q...", m.job, name)
}
func (m *sqlMeter) complete() {
	m.log.mu.Lock()
	defer m.log.mu.Unlock()
	m.end = time.Now()
	m.finishTable(m.end, m.bytes.Load())
	m.table = ""
}
func sqlRate(n int64, elapsed time.Duration) string {
	if n <= 0 || elapsed <= 0 {
		return "—"
	}
	return readableBytes(int64(float64(n)/elapsed.Seconds())) + "/s"
}
func sqlETA(n, total int64, elapsed time.Duration) string {
	if n <= 0 || n >= total || elapsed < time.Second {
		return ""
	}
	remaining := float64(total-n) / float64(n) * elapsed.Seconds()
	if remaining > 365*86400 {
		return ""
	}
	return " ETA ~" + (time.Duration(remaining+0.5) * time.Second).String()
}
func (p *backupProgress) renderSQL(st model.Stats) {
	m := p.sql
	now := time.Now()
	n := m.bytes.Load()
	elapsed := now.Sub(m.start)
	label := "SQL"
	total := p.bytes
	if !m.end.IsZero() {
		label = "Processing"
		total, n = n, st.ProcessedBytes
	}
	percent := "--"
	if total > 0 {
		percent = fmt.Sprintf("%d%%", min(99, int(100*float64(n)/float64(total))))
	}
	line := fmt.Sprintf("%s %s %s %s%s | %s %s (%s)", label, percent, readableBytes(n), sqlRate(n, elapsed), sqlETA(n, total, elapsed), p.sink, readableBytes(st.UploadedBytes), sqlRate(st.UploadedBytes, st.UploadTime))
	// Source bytes still to split are distinct from compressed bytes sent.
	st.SQLExportedBytes = m.bytes.Load()
	queued := st.SQLQueuedBytes()
	detail := fmt.Sprintf("reused %s | compression saved %s | queued %s", readableBytes(st.ReusedBytes), readableBytes(st.SavedBytes), readableBytes(queued))
	if n := m.staged.Load(); n > 0 {
		detail += " | staged " + readableBytes(n)
	}
	if m.table != "" {
		name := m.table
		if p.redact != nil {
			name = p.redact(name)
		}
		line += fmt.Sprintf(" | %q ~%s %s", shortPath(name, 24), readableBytes(n-m.offset), now.Sub(m.tableStart).Round(time.Second))
	}
	if !p.terminal {
		line += " | " + detail
	}
	if p.terminal {
		// Alternate views on one line so a long export never scrolls away.
		if (elapsed/(4*time.Second))%2 == 1 {
			line = label + " " + percent + " | " + detail
		}
		if st.PackWait > 0 {
			line += " | processing pack " + st.PackWait.Truncate(time.Second).String()
		}
		bar := "[<=>]"
		if total > 0 {
			filled := min(9, int(10*float64(n)/float64(total)))
			bar = "[" + strings.Repeat("=", filled) + ">" + strings.Repeat(" ", 9-filled) + "]"
		}
		fmt.Fprintf(p.out, "\r\033[2K%s %s", p.colors.paint(cyan, bar), line)
		p.lineActive = true
	} else if p.logLine != nil {
		p.logLine("Backup %s: %s", p.job, line)
	} else {
		io.WriteString(p.out, line+"\n")
	}
}
