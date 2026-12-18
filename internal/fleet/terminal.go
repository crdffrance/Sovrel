package fleet

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// A wire frame is a CLI template and typed metrics, never formatted stderr.
// The peer validates the same vocabulary even for a compromised sender.
type TerminalBatch struct {
	Plan  string
	Run   time.Time
	Lines []TerminalLine
}
type TerminalLine struct {
	Seq     int64
	At      time.Time
	Level   string
	Elapsed int64
	Code    string
	Table   string   `json:",omitempty"`
	Job     string   `json:",omitempty"`
	Values  []string `json:",omitempty"`
}

var terminalTemplates = map[string]string{
	"selected":         "Backing up %s selected sources.",
	"empty":            "Restore test skipped for @. No nonempty files.",
	"checked":          "Restore test passed for @ (%s bytes, snapshot [masked]).",
	"drill":            "Starting isolated full restore drill...",
	"drilled":          "Restore drill passed for @ in %s (snapshot [masked]).",
	"estimate":         "Size estimate unavailable.",
	"backup":           "Starting backup...",
	"restore":          "Starting restore...",
	"search":           "Searching restore points...",
	"dry-run":          "Previewing backup sources...",
	"status":           "Checking repository status...",
	"snapshots":        "Reading restore points...",
	"preview":          "Previewing retention without deleting backups...",
	"restore-progress": "Restore: %s / %s, %s files",
	"restore-count":    "Restore: %s (%s/%s)",
	"restore-partial":  "Partial restore: %s omitted entries or metadata.",
	"verify":           "Starting repository verification...",
	"prune":            "Starting retention cleanup...",
	"access":           "Checking repository access and backup lock...",
	"prepare":          "Preparing cache and backing up @...",
	"scan":             "Indexing sources for @...",
	"indexed":          "Index complete: %s files, about %s.",
	"sql":              "Preparing database backup @...",
	"sql-estimate":     "Previous SQL backup for @: %s in %s. Using this size as an estimate.",
	"sql-table":        "Exporting @ table [masked]...",
	"sql-tabledone":    "Exported @ table [masked] in %s (~%s).",
	"sql-start":        "Exporting database [masked] with a global SQL read lock.",
	"sql-unlocked":     "Exporting database [masked] without a global SQL read lock. MyISAM and MEMORY tables may contain data from different instants.",
	"sql-stage":        "Encrypted SQL staging file for @: %s on disk.",
	"sql-done":         "Database export complete for @ in %s (%s, %s).",
	"sql-data":         "SQL data for @: %s processed, %s reused, %s new, %s saved by compression.",
	"sql-upload":       "Repository uploads for @ took %s (%s content, %s metadata, %s active rate).",
	"sql-progress":     "Backup @: SQL %s %s %s | upload %s (%s) | reused %s | compression saved %s | queued %s",
	"sql-process":      "Backup @: Processing %s %s %s | upload %s (%s) | reused %s | compression saved %s | queued %s",
	"progress":         "Backup @: %s  %s / %s  %s files  uploaded %s (%s)",
	"processed":        "Backup @: 100%%  %s processed  %s files  uploaded %s",
	"snapshot":         "Snapshot saved: [masked] (%s files, %s read, %s reused, %s uploaded, %s verified).",
	"omitted":          "Snapshot [masked] is partial. Omitted source entries: %s.",
	"stopped":          "Backup @ stopped: %s",
	"error":            "Operation error: %s",
	"verify-progress":  "Verification: %s (%s/%s)",
	"quiet":            "Quiet backup active. Using one worker and pacing source chunks at 16 MiB/s.",
	"complete":         "Operation completed successfully.",
	"partial":          "Backup partial: %s omitted entries.",
	"finished":         "Backup completed successfully. Run verify and prune separately.",
	"warning":          "Warning [details available locally]",
}
var metric = regexp.MustCompile(`^(?:~?[0-9]{1,20}(?:\.[0-9]{1,6})?(?:%| (?:B|KiB|MiB|GiB|TiB)(?:/s)?)?|(?:[0-9.]{1,20}(?:ms|µs|ns|s|m|h)){1,4}|--|—|denied|busy|missing|network|interrupted|io|timeout|space|readonly|dns|certificate|sql-exit|quota|integrity)$`)

// Only simple SQL identifiers may appear in the two table progress frames.
var sqlIdentifier = regexp.MustCompile("^[\\pL\\pN_-]{1,64}$")

func ValidTableName(name string) bool { return sqlIdentifier.MatchString(name) }

func (l TerminalLine) Valid() bool {
	if l.Table != "" && (l.Job == "" || (l.Code != "sql-table" && l.Code != "sql-tabledone") || !ValidTableName(l.Table)) {
		return false
	}
	f, ok := terminalTemplates[l.Code]
	if !ok || l.Seq < 1 || l.At.IsZero() || l.Elapsed < 0 || len(l.Values) != strings.Count(f, "%s") || l.Job != "" && !JobID(l.Job) {
		return false
	}
	if l.Level != "INFO" && l.Level != "WARN" && l.Level != "ERRO" {
		return false
	}
	for _, v := range l.Values {
		if len(v) > 56 || !metric.MatchString(v) {
			return false
		}
	}
	return true
}
func (l TerminalLine) Render() string {
	if !l.Valid() {
		return ""
	}
	args := make([]any, len(l.Values))
	for i, v := range l.Values {
		args[i] = v
	}
	text := fmt.Sprintf("%s[%04d] ", l.Level, l.Elapsed) + fmt.Sprintf(terminalTemplates[l.Code], args...)
	if l.Table != "" {
		text = strings.Replace(text, "table [masked]", "table "+l.Table, 1)
	}
	return text
}
func (b TerminalBatch) Valid(now time.Time) bool {
	if len(b.Lines) < 1 || len(b.Lines) > 48 || b.Run.IsZero() || b.Run.After(now.Add(time.Minute)) || b.Run.Before(now.Add(-30*24*time.Hour)) {
		return false
	}
	var prev int64
	for _, l := range b.Lines {
		if !l.Valid() || l.Seq <= prev || l.At.After(now.Add(time.Minute)) || l.At.Before(now.Add(-5*time.Minute)) {
			return false
		}
		prev = l.Seq
	}
	return true
}
