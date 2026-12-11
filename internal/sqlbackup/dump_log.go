package sqlbackup

import (
	"bytes"
	"io"
	"strings"
)

// dumpLog separates table progress from client diagnostics. MySQL and MariaDB
// put their verbose status on stderr and the SQL data on stdout.
type dumpLog struct {
	table       func(string)
	diagnostics io.Writer
	line        []byte
	tooLong     bool
}

func (l *dumpLog) Write(p []byte) (int, error) {
	const maxLine = 16 << 10
	size := len(p)
	for len(p) > 0 {
		part, rest, newline := bytes.Cut(p, []byte{'\n'})
		if !l.tooLong && len(part) <= maxLine-len(l.line) {
			l.line = append(l.line, part...)
		} else {
			l.tooLong = true
		}
		if !newline {
			break
		}
		l.flush()
		p = rest
	}
	return size, nil
}

func (l *dumpLog) flush() {
	line := strings.TrimSuffix(string(l.line), "\r")
	l.line = l.line[:0]
	if l.tooLong {
		l.tooLong = false
		return
	}
	if name, ok := strings.CutPrefix(line, "-- Retrieving table structure for table "); ok {
		if name, ok := strings.CutSuffix(name, "..."); ok && name != "" {
			l.table(name)
		}
		return
	}
	// Ignore connection chatter and redundant per-table messages. Preserve
	// errors and warnings from the client for failed exports.
	if line != "" && (!strings.HasPrefix(line, "-- ") || strings.HasPrefix(line, "-- Warning:")) {
		_, _ = io.WriteString(l.diagnostics, line+"\n")
	}
}
