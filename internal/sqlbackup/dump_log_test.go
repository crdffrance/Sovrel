package sqlbackup

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestDumpLogReportsTablesAndPreservesDiagnostics(t *testing.T) {
	var diagnostics bytes.Buffer
	var tables []string
	log := &dumpLog{
		table:       func(table string) { tables = append(tables, table) },
		diagnostics: &diagnostics,
	}
	for _, chunk := range []string{
		"-- Connecting to private-host...\n-- Retrieving table structure for ta",
		"ble éléments...\r\n-- Sending SELECT query...\n",
		strings.Repeat("x", 20<<10),
		"\nmysqldump: error reading rows\n-- Retrieving table structure for table orders......",
	} {
		if n, err := io.WriteString(log, chunk); err != nil || n != len(chunk) {
			t.Fatalf("write: %d bytes, %v", n, err)
		}
	}
	log.flush()
	if !slices.Equal(tables, []string{"éléments", "orders..."}) {
		t.Fatalf("unexpected tables: %q", tables)
	}
	if got := diagnostics.String(); got != "mysqldump: error reading rows\n" {
		t.Fatalf("unexpected diagnostics: %q", got)
	}
}
