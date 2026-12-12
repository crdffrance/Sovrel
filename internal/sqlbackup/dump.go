// Package sqlbackup exports logical dumps for the backup engine.
package sqlbackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
)

// Progress reports the dump client's activity. Table may run concurrently with
// the reader of the SQL stream. Exported is called only after a successful dump.
type Progress struct {
	Started  func()
	Table    func(string)
	Exported func(time.Duration)
}

func Dump(ctx context.Context, cacheDir string, job model.Job, progress Progress, consume func(io.Reader) error) error {
	db := job.Database
	if db == nil {
		return fmt.Errorf("job %q has no database", job.Name)
	}
	bestEffort := db.Consistency == model.SQLBestEffort
	if bestEffort && db.DefaultsFile != "" {
		return errors.New("best-effort SQL backups require local socket authentication without a defaults_file")
	}
	client, tool := "mysql", "mysqldump"
	if db.Engine == "mariadb" {
		client, tool = "mariadb", "mariadb-dump"
	}
	// Avoid implicit client option files when using the local socket. MySQL
	// also reads login paths with --no-defaults, so disable them explicitly.
	// Explicit defaults_file preserves password and remote connections.
	connection := []string{"--no-defaults", "--protocol=socket", "--host=localhost"}
	if db.Engine == "mysql" {
		connection = []string{"--no-defaults", "--no-login-paths", "--protocol=socket", "--host=localhost"}
	}
	if db.DefaultsFile != "" {
		file, err := os.Open(db.DefaultsFile)
		if err != nil {
			return err
		}
		info, err := file.Stat()
		if err == nil {
			if !info.Mode().IsRegular() {
				err = fmt.Errorf("database defaults_file must be a regular file")
			} else {
				err = privatefile.CheckOpen(file, info)
			}
		}
		file.Close()
		if err != nil {
			return fmt.Errorf("database defaults_file must be private: %w", err)
		}
		connection = []string{"--defaults-file=" + db.DefaultsFile}
	} else {
		current, err := user.Current()
		if err != nil {
			return fmt.Errorf("identify local socket user: %w", err)
		}
		connection = append(connection, "--user="+current.Username)
	}
	locked := db.Consistency == model.SQLLocked
	query := "SELECT DISTINCT COALESCE(UPPER(ENGINE), 'UNKNOWN') FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_TYPE='BASE TABLE'"
	if locked || bestEffort {
		query += " AND COALESCE(UPPER(ENGINE), 'UNKNOWN') NOT IN ('INNODB', 'MYISAM', 'MEMORY')"
	} else {
		query += " AND COALESCE(UPPER(ENGINE), 'UNKNOWN') <> 'INNODB'"
	}
	checkArgs := append(append([]string{}, connection...), "--batch", "--skip-column-names", "--database="+db.Name, "--execute="+query)
	check := exec.CommandContext(ctx, client, checkArgs...)
	check.Stderr = os.Stderr
	out, err := check.Output()
	if err != nil {
		return fmt.Errorf("%s storage-engine check: %w", client, err)
	}
	if engines := strings.TrimSpace(string(out)); engines != "" {
		engines = strings.Join(strings.Fields(engines), ", ")
		if locked || bestEffort {
			return fmt.Errorf("%s SQL backup does not support table engines %s: supply a consistent external dump as a file source", db.Consistency, engines)
		}
		return fmt.Errorf("non-InnoDB tables (%s): choose locked or best-effort consistency for MyISAM or MEMORY, or supply a consistent external dump as a file source", engines)
	}
	args := append(append([]string{}, connection...), "--quick", "--routines", "--events", "--triggers", "--skip-dump-date", "--hex-blob")
	if db.Engine == "mysql" {
		args = append(args, "--set-gtid-purged=OFF", "--no-tablespaces")
	}
	stderr := io.Writer(os.Stderr)
	var log *dumpLog
	if progress.Table != nil {
		args = append(args, "--verbose")
		log = &dumpLog{table: progress.Table, diagnostics: stderr}
		stderr = log
		defer log.flush()
	}
	if progress.Started != nil {
		progress.Started()
	}
	start := time.Now()
	exported := func() {
		if log != nil {
			log.flush()
		}
		if progress.Exported != nil {
			progress.Exported(time.Since(start))
		}
	}
	if locked {
		args = append(args, "--skip-force", "--lock-all-tables", db.Name)
		timeout := db.LockTimeout
		if timeout == 0 {
			timeout = model.DefaultSQLLockTimeout
		}
		return captureStagedDump(ctx, cacheDir, tool, args, stderr, timeout, func(r io.Reader) error {
			exported()
			return consume(r)
		})
	}
	if bestEffort {
		args = append(args, "--skip-force", "--single-transaction", "--skip-lock-tables", db.Name)
		return captureStagedDump(ctx, cacheDir, tool, args, stderr, 0, func(r io.Reader) error {
			exported()
			return consume(r)
		})
	}
	args = append(args, "--single-transaction", db.Name)
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, tool, args...)
	cmd.Stderr = stderr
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
	exported()
	return nil
}

// Close the SQL connection before repository I/O can delay the consumer.
func captureStagedDump(ctx context.Context, cacheDir, tool string, args []string, stderr io.Writer, timeout time.Duration, consume func(io.Reader) error) error {
	file, err := os.CreateTemp(cacheDir, ".sovrel-sql-*")
	if err != nil {
		return fmt.Errorf("create private SQL staging file: %w", err)
	}
	name := file.Name()
	defer func() {
		file.Close()
		if name != "" {
			os.Remove(name)
		}
	}()
	if runtime.GOOS == "windows" {
		if err := privatefile.Restrict(name, 0600); err != nil {
			return fmt.Errorf("protect SQL staging file: %w", err)
		}
	} else if err := os.Remove(name); err != nil {
		return fmt.Errorf("unlink SQL staging file: %w", err)
	} else {
		name = ""
	}

	dumpCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		dumpCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(dumpCtx, tool, args...)
	cmd.Stdout, cmd.Stderr = file, stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(dumpCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%s locked export exceeded %s: %w", tool, timeout, context.DeadlineExceeded)
		}
		return fmt.Errorf("%s failed, dump discarded: %w", tool, err)
	}
	cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind SQL staging file: %w", err)
	}
	return consume(file)
}
