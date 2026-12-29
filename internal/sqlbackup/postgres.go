package sqlbackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
)

var tableName = regexp.MustCompile("^[a-zA-Z_][a-zA-Z_0-9]*$")
var pgIdentifier = regexp.MustCompile("^[a-zA-Z_0-9][a-zA-Z_0-9.-]*$")

func ValidateScope(db model.Database) error {
	if db.Engine == "sqlite" {
		if !filepath.IsAbs(db.Name) || filepath.Clean(db.Name) != db.Name || strings.HasPrefix(filepath.ToSlash(db.Name), "//") || db.Table != "" || db.DefaultsFile != "" || db.LockTimeout != 0 || db.Consistency != "" && db.Consistency != model.SQLTransaction {
			return errors.New("SQLite needs an absolute local database path without table, credentials or lock settings")
		}
	}
	if db.PITRBase != "" || db.BinlogDir != "" {
		if db.Engine != "mariadb" && db.Engine != "mysql" || !filepath.IsAbs(db.PITRBase) || !filepath.IsAbs(db.BinlogDir) || db.DefaultsFile != "" || db.Table != "" || db.LockTimeout != 0 || db.Consistency != "" && db.Consistency != model.SQLTransaction || !tableName.MatchString(db.Name) {
			return errors.New("point-in-time backup requires a dedicated MySQL or MariaDB database, an absolute pitr_base and binlog_dir, and no table, credentials or lock settings")
		}
	}
	if db.Table != "" && !tableName.MatchString(db.Table) {
		return errors.New("use a single table name with letters, digits and underscores")
	}
	if db.Engine != "postgresql" {
		if db.PGUser != "" || db.PGHost != "" {
			return errors.New("pg_host and pg_user require PostgreSQL")
		}
		return nil
	}
	if db.Consistency != "" && db.Consistency != model.SQLTransaction || db.LockTimeout != 0 {
		return errors.New("PostgreSQL requires transaction consistency")
	}
	if !pgIdentifier.MatchString(db.Name) || db.PGUser != "" && !pgIdentifier.MatchString(db.PGUser) || db.PGHost != "" && !pgIdentifier.MatchString(db.PGHost) {
		return errors.New("use a simple PostgreSQL database name, host and role")
	}
	if db.DefaultsFile != "" && !filepath.IsAbs(db.DefaultsFile) {
		return errors.New("expected an absolute pgpass file path")
	}
	return nil
}

// libpq accepts connection strings as database names. ValidateScope limits
// the argument to a literal identifier. Never inherit service or password
// overrides in privileged agents.
func pgEnvironment(db model.Database) []string {
	env := []string{"PGCONNECT_TIMEOUT=10", "PGPORT=5432", "LC_ALL=C"}
	if runtime.GOOS == "windows" {
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	if db.DefaultsFile != "" {
		env = append(env, "PGPASSFILE="+db.DefaultsFile)
	}
	if db.PGUser != "" {
		env = append(env, "PGUSER="+db.PGUser)
	}
	if db.PGHost != "" {
		env = append(env, "PGHOST="+db.PGHost)
		if db.PGHost != "localhost" && db.PGHost != "127.0.0.1" {
			env = append(env, "PGSSLMODE=verify-full")
		}
	}
	return env
}

func dumpPostgres(ctx context.Context, db model.Database, progress Progress, consume func(io.Reader, time.Time) error) error {
	if db.DefaultsFile != "" {
		f, err := os.Open(db.DefaultsFile)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err == nil {
			if !st.Mode().IsRegular() {
				err = errors.New("pgpass must be a regular file")
			} else {
				err = privatefile.CheckOpen(f, st)
			}
		}
		f.Close()
		if err != nil {
			return fmt.Errorf("private pgpass file: %w", err)
		}
	}
	tool, err := trustedSQLExecutable("pg_dump")
	if err != nil {
		return err
	}
	args := []string{"--no-password", "--format=plain", "--no-owner", "--no-privileges", "--lock-wait-timeout=5s", "--dbname=" + db.Name}
	if db.Table != "" {
		args = append(args, "--strict-names", "--table=public.\""+db.Table+"\"")
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, tool, args...)
	cmd.Env = pgEnvironment(db)
	stream, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	if progress.Started != nil {
		progress.Started()
	}
	if db.Table != "" && progress.Table != nil {
		progress.Table(db.Table)
	}
	if err := consume(progress.monitor(stream), start.UTC()); err != nil {
		cancel()
		stream.Close()
		_ = cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("pg_dump failed, check role and database permissions: %w", err)
	}
	if progress.Exported != nil {
		progress.Exported(time.Since(start))
	}
	return nil
}

func Discover(ctx context.Context, engine string) ([]string, error) {
	var args []string
	var tool string
	switch engine {
	case "postgresql":
		tool = "psql"
		args = []string{"-X", "--no-password", "--dbname=postgres", "-At", "--command=SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate AND datname <> 'postgres' ORDER BY datname"}
	case "mysql", "mariadb":
		tool = engine
		args = []string{"--no-defaults"}
		if engine == "mysql" {
			args = append(args, "--no-login-paths")
		}
		args = append(args, "--protocol=socket", "--host=localhost", "--batch", "--skip-column-names", "--execute=SELECT SCHEMA_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME NOT IN ('mysql','sys','information_schema','performance_schema') ORDER BY SCHEMA_NAME")
	default:
		return nil, errors.New("choose mysql, mariadb or postgresql")
	}
	bin, err := trustedSQLExecutable(tool)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if engine == "postgresql" {
		cmd.Env = pgEnvironment(model.Database{})
	}
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("local discovery failed using %s: %w", tool, err)
	}
	var names []string
	for _, s := range strings.Split(string(data), "\n") {
		s = strings.TrimSuffix(s, "\r")
		if pgIdentifier.MatchString(s) {
			names = append(names, s)
		}
	}
	return names, nil
}
