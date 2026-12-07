// Package sqlbackup streams a logical dump straight into the file backup engine.
package sqlbackup

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"sovrel.local/sovrel/internal/model"
)

func Dump(ctx context.Context, job model.Job, consume func(io.Reader) error) error {
	db := job.Database
	if db == nil {
		return fmt.Errorf("job %q has no database", job.Name)
	}
	info, err := os.Stat(db.DefaultsFile)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("database defaults_file must be a private regular file (0600 or 0400)")
	}
	client, tool := "mysql", "mysqldump"
	if db.Engine == "mariadb" {
		client, tool = "mariadb", "mariadb-dump"
	}
	defaults := "--defaults-file=" + db.DefaultsFile
	// The transaction-based dump is safe only for transactional tables.
	query := "SELECT DISTINCT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE' AND UPPER(ENGINE)<>'INNODB'"
	check := exec.CommandContext(ctx, client, defaults, "--batch", "--skip-column-names", "--database="+db.Name, "--execute="+query)
	check.Stderr = os.Stderr
	out, err := check.Output()
	if err != nil {
		return fmt.Errorf("%s storage-engine check: %w", client, err)
	}
	if engines := strings.TrimSpace(string(out)); engines != "" {
		return fmt.Errorf("non-InnoDB tables (%s): supply a quiesced external dump as a file source", engines)
	}
	args := []string{defaults, "--single-transaction", "--quick", "--routines", "--events", "--triggers", "--skip-dump-date", "--hex-blob"}
	if db.Engine == "mysql" {
		args = append(args, "--set-gtid-purged=OFF", "--no-tablespaces")
	}
	args = append(args, db.Name)
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, tool, args...)
	cmd.Stderr = os.Stderr
	r, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	consumeErr := consume(r)
	if consumeErr != nil {
		cancel()
		r.Close()
	}
	waitErr := cmd.Wait()
	if consumeErr != nil {
		return consumeErr
	}
	if waitErr != nil {
		return fmt.Errorf("%s failed, dump discarded: %w", tool, waitErr)
	}
	return nil
}
