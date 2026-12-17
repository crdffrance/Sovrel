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
	Bytes    func(int)
	Overlap  bool
	Prepare  func(io.Reader)
	Started  func()
	Table    func(string)
	Exported func(time.Duration)
}

func Dump(ctx context.Context, stage *Stage, job model.Job, progress Progress, consume func(io.Reader, time.Time) error) error {
	db := job.Database
	if db == nil {
		return fmt.Errorf("job %q has no database", job.Name)
	}
	if err := ValidateScope(*db); err != nil {
		return err
	}
	if db.PITRBase != "" {
		return errors.New("point-in-time jobs require binlog capture")
	}
	if db.Engine == "postgresql" {
		return dumpPostgres(ctx, *db, progress, consume)
	}
	bestEffort := db.Consistency == model.SQLBestEffort
	if bestEffort && db.DefaultsFile != "" {
		return errors.New("best-effort SQL backups require local socket authentication without a defaults_file")
	}
	client, tool := "mysql", "mysqldump"
	if db.Engine == "mariadb" {
		client, tool = "mariadb", "mariadb-dump"
	}
	clientExecutable, err := trustedSQLExecutable(client)
	if err != nil {
		return fmt.Errorf("%s SQL client: %w", client, err)
	}
	toolExecutable, err := trustedSQLExecutable(tool)
	if err != nil {
		return fmt.Errorf("%s SQL dump client: %w", tool, err)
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
	if db.Table != "" {
		query += " AND TABLE_NAME='" + db.Table + "'"
	}
	checkArgs := append(append([]string{}, connection...), "--batch", "--skip-column-names", "--database="+db.Name, "--execute="+query)
	check := exec.CommandContext(ctx, clientExecutable, checkArgs...)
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
	args := append(append([]string{}, connection...), "--quick", "--triggers", "--skip-dump-date", "--hex-blob")
	if db.Table == "" {
		args = append(args, "--routines", "--events")
	}
	target := []string{db.Name}
	if db.Table != "" {
		target = append(target, db.Table)
	}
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
	if locked || bestEffort {
		if stage == nil {
			return errors.New("SQL staging is required for this consistency mode")
		}
		dumpCtx := ctx
		var timeout time.Duration
		cancel := func() {}
		if locked {
			args = append(args, "--skip-force", "--lock-all-tables")
			timeout = db.LockTimeout
			if timeout == 0 {
				timeout = model.DefaultSQLLockTimeout
			}
			dumpCtx, cancel = context.WithTimeout(ctx, timeout)
		} else {
			args = append(args, "--skip-force", "--single-transaction", "--skip-lock-tables")
		}
		defer cancel()
		args = append(args, target...)
		overlap := bestEffort && progress.Overlap && runtime.GOOS != "windows"
		export := func(output io.Writer) error {
			cmd := exec.CommandContext(dumpCtx, toolExecutable, args...)
			if !overlap && bestEffort && progress.Prepare != nil {
				reader, writer := io.Pipe()
				done := make(chan struct{})
				go func() { defer close(done); defer reader.Close(); progress.Prepare(reader) }()
				defer func() { writer.Close(); <-done }()
				output = io.MultiWriter(output, writer)
			}
			if progress.Bytes != nil {
				output = countedOutput{output, progress.Bytes}
			}
			cmd.Stdout, cmd.Stderr = output, stderr
			if err := cmd.Run(); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(dumpCtx.Err(), context.DeadlineExceeded) {
					return fmt.Errorf("%s locked export exceeded %s: %w", tool, timeout, context.DeadlineExceeded)
				}
				return fmt.Errorf("%s failed, dump discarded: %w", tool, err)
			}
			return nil
		}
		if overlap {
			return stage.pipeline(ctx, start, export, consume, exported)
		}
		err := stage.capture(ctx, start, export)
		cancel()
		if err != nil {
			return err
		}
		exported()
		// The dump client has exited before any repository writes can stall it.
		return stage.Read(ctx, consume)
	}
	args = append(append(args, "--single-transaction"), target...)
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, toolExecutable, args...)
	cmd.Stderr = stderr
	r, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	consumeErr := consume(progress.monitor(r), start.UTC())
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

// Observe raw stdout, independently of encrypted staging and repository speed.
type countedOutput struct {
	out io.Writer
	add func(int)
}

func (w countedOutput) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	w.add(n)
	return n, err
}
func (p Progress) monitor(r io.Reader) io.Reader {
	if p.Bytes == nil {
		return r
	}
	return io.TeeReader(r, countedOutput{io.Discard, p.Bytes})
}
