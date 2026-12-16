package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/vault"
)

// Authenticated local history. This does not detect replacement of the
// entire file with an older authentic version or loss of the local cache.
type auditEntry struct {
	At                        time.Time
	DurationMS                int64
	Operation, Origin, Result string
}

const auditDomain = "local-operations-v1"

func auditPath(c Config, v *vault.Vault) string {
	return filepath.Join(c.CacheDir, "audit-"+v.Fingerprint()+".bin")
}
func readAudit(c Config, v *vault.Vault) ([]auditEntry, error) {
	data, e := readDaemonStateFile(auditPath(c, v))
	if e != nil {
		return nil, e
	}
	plain, e := v.Open(auditDomain, data)
	if e != nil {
		return nil, errors.New("local audit authentication failed")
	}
	var records []auditEntry
	if json.Unmarshal(plain, &records) != nil || len(records) > 1024 {
		return nil, errors.New("invalid local audit history")
	}
	return records, nil
}

// Called while holding the repository lease. Never include SQL statements,
// source paths, arguments, credentials, or raw errors.
func recordAudit(c Config, v *vault.Vault, cmd string, start time.Time, automatic bool, result error) error {
	records, err := readAudit(c, v)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	event := auditEntry{At: start.UTC(), DurationMS: time.Since(start).Milliseconds(), Operation: cmd, Origin: "manual", Result: "complete"}
	if automatic {
		event.Origin = "agent"
	}
	switch result.(type) {
	case nil:
	case PartialBackupError, maint.PartialRestoreError:
		event.Result = "partial"
	default:
		event.Result = "failed"
	}
	records = append(records, event)
	if len(records) > 1024 {
		records = records[len(records)-1024:]
	}
	raw, err := json.Marshal(records)
	if err != nil {
		return err
	}
	sealed, err := v.Seal(auditDomain, raw)
	if err != nil {
		return err
	}
	return saveAgentRecord(c.CacheDir, auditPath(c, v), sealed)
}
func showAudit(path string, out io.Writer) error {
	c, e := readConfig(path)
	if e != nil {
		return e
	}
	if e = validateRootOperationState(c); e != nil {
		return e
	}
	v, e := vault.Load(c.LocalVault, c.SecretFile)
	if e != nil {
		return e
	}
	events, e := readAudit(c, v)
	if errors.Is(e, os.ErrNotExist) {
		return errors.New("no local audit history available")
	}
	if e != nil {
		return e
	}
	for _, r := range events {
		if _, e = fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%dms\n", r.At.Format(time.RFC3339), r.Origin, r.Operation, r.Result, r.DurationMS); e != nil {
			return e
		}
	}
	return nil
}
