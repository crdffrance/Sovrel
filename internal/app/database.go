package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/sqlbackup"
)

func databaseSourceName(db *model.Database) string {
	if db.PITRBase != "" {
		return db.Name + " (PITR)"
	}
	if db.Table != "" {
		return db.Name + "." + db.Table
	}
	return db.Name
}

type DesktopDatabase struct {
	PITRBase  string `json:"pitr_base,omitempty"`
	BinlogDir string `json:"binlog_dir,omitempty"`
	Table     string `json:"table,omitempty"`
	Job       string `json:"job"`
	Engine    string `json:"engine"`
	Database  string `json:"database"`
	Host      string `json:"host"`
	Username  string `json:"username"`
	Password  string `json:"password"`
}

func AddDesktopDatabase(request DesktopDatabase) (string, error) {
	return AddDesktopDatabaseAt(request, "default")
}

func AddDesktopDatabaseAt(request DesktopDatabase, planName string) (string, error) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return "", errors.New("desktop database setup is unavailable on this platform")
	}
	archive := request.PITRBase != "" || request.BinlogDir != ""
	if !nameOK(request.Job) || request.Database == "" || !archive && (request.Username == "" || request.Password == "") {
		return "", errors.New("job, database, username and password are required")
	}
	if request.Engine != "mysql" && request.Engine != "mariadb" && request.Engine != "postgresql" {
		return "", errors.New("database engine must be mysql, mariadb or postgresql")
	}
	if request.Host == "" {
		request.Host = "localhost"
	}
	for _, value := range []string{request.Database, request.Host, request.Username, request.Password} {
		if strings.ContainsAny(value, "\x00\r\n") {
			return "", errors.New("database settings cannot contain line breaks")
		}
	}
	if strings.HasPrefix(request.Database, "-") || strings.ContainsAny(request.Host, " /\\\t;#=\"'") {
		return "", errors.New("invalid database or host name")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return "", err
	}
	layout, err = planLayout(layout, defaultPlanName(planName))
	if err != nil {
		return "", err
	}
	if archive {
		if request.Table != "" || request.Username != "" || request.Password != "" {
			return "", errors.New("binary log archiving does not use a table selection or credentials")
		}
		var out, log strings.Builder
		err = runDatabase(layout.config, []string{"add", "--engine", request.Engine, "--database", request.Database, "--pitr-base", request.PITRBase, "--binlog-dir", request.BinlogDir, request.Job}, &out, &log)
		return strings.TrimSpace(out.String()), err
	}
	name := filepath.Join(layout.admin, "database-"+request.Job+".cnf")
	if _, err := os.Lstat(name); err == nil {
		return "", errors.New("database credentials file already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	escape := func(value string) string {
		return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(value) + "\""
	}
	content := "[client]\nhost=" + escape(request.Host) + "\nuser=" + escape(request.Username) + "\npassword=" + escape(request.Password) + "\n"
	args := []string{"add", "--engine", request.Engine, "--database", request.Database, "--defaults-file", name}
	if request.Table != "" {
		args = append(args, "--table", request.Table)
	}
	if request.Engine == "postgresql" {
		if strings.ContainsAny(request.Database+request.Host+request.Username, "*:\\") {
			return "", errors.New("invalid pgpass field")
		}
		content = strings.Join([]string{request.Host, "5432", request.Database, request.Username, strings.NewReplacer("\\", "\\\\", ":", "\\:").Replace(request.Password)}, ":") + "\n"
		args = append(args, "--pg-host", request.Host, "--pg-user", request.Username)
	}
	uid, gid, err := setupIdentity(layout)
	if err != nil {
		return "", err
	}
	if err := writeSetupFile(name, []byte(content), 0600, uid, gid); err != nil {
		return "", err
	}
	var out, log strings.Builder
	err = runDatabase(layout.config, append(args, request.Job), &out, &log)
	if err != nil {
		os.Remove(name)
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}

func RemoveDesktopDatabase(job string) (string, error) {
	return RemoveDesktopDatabaseAt(job, "default")
}

func RemoveDesktopDatabaseAt(job, planName string) (string, error) {
	if !nameOK(job) {
		return "", errors.New("invalid database backup name")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return "", err
	}
	layout, err = planLayout(layout, defaultPlanName(planName))
	if err != nil {
		return "", err
	}
	config, err := readConfig(layout.config)
	if err != nil {
		return "", err
	}
	owned := ""
	for _, entry := range config.Jobs {
		if entry.Name == job && entry.Database != nil {
			candidate := filepath.Join(layout.admin, "database-"+job+".cnf")
			if entry.Database.DefaultsFile == candidate {
				owned = candidate
			}
			break
		}
	}
	var out, log strings.Builder
	if err := runDatabase(layout.config, []string{"remove", job}, &out, &log); err != nil {
		return "", err
	}
	if owned != "" {
		if err := os.Remove(owned); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return strings.TrimSpace(out.String()), nil
}

func validateSQLConsistency(consistency string, timeout time.Duration) error {
	switch consistency {
	case "", model.SQLTransaction, model.SQLLocked, model.SQLBestEffort:
	default:
		return errors.New("database consistency must be transaction, locked or best-effort")
	}
	if timeout < 0 || (timeout != 0 && consistency != model.SQLLocked) {
		return errors.New("database lock_timeout must be non-negative and requires locked consistency")
	}
	return nil
}

func runDatabase(configPath string, args []string, out, log io.Writer) error {
	if len(args) == 0 {
		return errors.New("use database list, database add NAME, database set NAME, or database remove NAME")
	}
	switch args[0] {
	case "discover":
		if len(args) != 2 {
			return errors.New("use database discover mariadb|mysql|postgresql")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		names, err := sqlbackup.Discover(ctx, args[1])
		if err != nil {
			return err
		}
		for _, name := range names {
			fmt.Fprintln(out, name)
		}
		return nil
	case "list":
		if len(args) != 1 {
			return errors.New("database list takes no arguments")
		}
		config, err := readConfig(configPath)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, "BACKUP NAME\tENGINE\tDATABASE")
		for _, job := range config.Jobs {
			if job.Database != nil {
				fmt.Fprintf(out, "%s\t%s\t%s\n", job.Name, job.Database.Engine, databaseSourceName(job.Database))
			}
		}
		return nil
	case "add":
		flags := flag.NewFlagSet("database add", flag.ContinueOnError)
		flags.SetOutput(log)
		engine := flags.String("engine", "mariadb", "mysql, mariadb, postgresql or sqlite (absolute local path)")
		table := flags.String("table", "", "single table name")
		base := flags.String("pitr-base", "", "coordinate-bearing SQL dump for a dedicated instance")
		logs := flags.String("binlog-dir", "", "directory with rotating binary logs")
		pgHost := flags.String("pg-host", "", "PostgreSQL host")
		pgUser := flags.String("pg-user", "", "PostgreSQL role")
		database := flags.String("database", "", "database name")
		defaults := flags.String("defaults-file", "", "private client defaults file")
		consistency := flags.String("consistency", "", "transaction, locked or best-effort (default: best-effort for local sockets, transaction with --defaults-file)")
		timeout := flags.Duration("lock-timeout", 0, "deadline for acquiring the SQL lock and exporting the database (default 5m)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 || !nameOK(flags.Arg(0)) || *database == "" {
			return errors.New("use database add --engine mysql|mariadb|postgresql|sqlite --database DB [--table TABLE] [--defaults-file FILE] [--consistency transaction|locked|best-effort] NAME")
		}
		// Choose and persist the default only when creating a job. Existing
		// configurations without a consistency field remain transactional.
		if *consistency == "" {
			*consistency = model.SQLTransaction
			if *defaults == "" && *engine != "postgresql" && *engine != "sqlite" && *base == "" {
				*consistency = model.SQLBestEffort
			}
		}
		if err := validateSQLConsistency(*consistency, *timeout); err != nil {
			return err
		}
		if *consistency == model.SQLBestEffort && *defaults != "" {
			return errors.New("best-effort SQL backups require local socket authentication without a defaults_file")
		}
		if *engine != "mysql" && *engine != "mariadb" && *engine != "postgresql" && *engine != "sqlite" {
			return errors.New("database engine must be mysql, mariadb, postgresql or sqlite")
		}
		if runtime.GOOS == "windows" && *engine != "sqlite" && *defaults == "" && *base == "" {
			return errors.New("Windows database backups require a private --defaults-file")
		}
		if *defaults != "" {
			if !filepath.IsAbs(*defaults) {
				return errors.New("defaults file must have an absolute path")
			}
			file, err := os.Open(*defaults)
			if err != nil {
				return err
			}
			info, err := file.Stat()
			if err == nil {
				if !info.Mode().IsRegular() {
					err = errors.New("defaults file must be a regular file")
				} else {
					err = privatefile.CheckOpen(file, info)
				}
			}
			file.Close()
			if err != nil {
				return err
			}
		}
		config, err := readConfig(configPath)
		if err != nil {
			return err
		}
		for _, job := range config.Jobs {
			if job.Name == flags.Arg(0) {
				return fmt.Errorf("backup name %s is already used", job.Name)
			}
		}
		if err := editConfigYAML(configPath, func(root *yaml.Node) error {
			jobs := yamlField(root, "backups")
			if jobs == nil {
				jobs = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
				root.Content = append(root.Content, yamlScalar("backups"), jobs)
			}
			if jobs.Kind != yaml.SequenceNode {
				return errors.New("backups must be a YAML list")
			}
			entry := yamlMapping("name", flags.Arg(0))
			db := yamlMapping("engine", *engine, "name", *database)
			for _, field := range []struct{ k, v string }{{"pitr_base", *base}, {"binlog_dir", *logs}, {"table", *table}, {"pg_host", *pgHost}, {"pg_user", *pgUser}} {
				if field.v != "" {
					setConfigScalar(db, field.k, field.v)
				}
			}
			if *defaults != "" {
				db.Content = append(db.Content, yamlScalar("defaults_file"), yamlScalar(filepath.Clean(*defaults)))
			}
			setConfigScalar(db, "consistency", *consistency)
			if *timeout != 0 {
				setConfigScalar(db, "lock_timeout", timeout.String())
			}
			entry.Content = append(entry.Content, yamlScalar("database"), db)
			jobs.Content = append(jobs.Content, entry)
			return nil
		}); err != nil {
			return err
		}
		if *base != "" {
			fmt.Fprintf(out, "Added point-in-time archive %s. Use a dedicated server. Closed binary logs include all databases on this instance. The active log is excluded.\n", flags.Arg(0))
			return nil
		}
		fmt.Fprintf(out, "Added database backup %s with %s consistency.\n", flags.Arg(0), *consistency)
		if *consistency == model.SQLBestEffort {
			fmt.Fprintln(log, "No global SQL read lock. MyISAM and MEMORY tables may contain data from different instants.")
		}
		return nil
	case "set":
		flags := flag.NewFlagSet("database set", flag.ContinueOnError)
		flags.SetOutput(log)
		consistency := flags.String("consistency", "", "transaction, locked or best-effort")
		timeout := flags.Duration("lock-timeout", 0, "deadline for acquiring the SQL lock and exporting the database (default 5m)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 || !nameOK(flags.Arg(0)) || *consistency == "" {
			return errors.New("use database set --consistency transaction|locked|best-effort [--lock-timeout DURATION] NAME")
		}
		if err := validateSQLConsistency(*consistency, *timeout); err != nil {
			return err
		}
		explicitTimeout := false
		flags.Visit(func(f *flag.Flag) { explicitTimeout = explicitTimeout || f.Name == "lock-timeout" })
		name := flags.Arg(0)
		if err := editConfigYAML(configPath, func(root *yaml.Node) error {
			if jobs := yamlField(root, "backups"); jobs != nil && jobs.Kind == yaml.SequenceNode {
				for _, job := range jobs.Content {
					field, db := yamlField(job, "name"), yamlField(job, "database")
					if field == nil || field.Value != name || db == nil || db.Kind != yaml.MappingNode {
						continue
					}
					if defaults := yamlField(db, "defaults_file"); *consistency == model.SQLBestEffort && defaults != nil && defaults.Value != "" {
						return errors.New("best-effort SQL backups require local socket authentication without a defaults_file")
					}
					setConfigScalar(db, "consistency", *consistency)
					switch {
					case *consistency != model.SQLLocked || explicitTimeout && *timeout == 0:
						removeConfigField(db, "lock_timeout")
					case explicitTimeout:
						setConfigScalar(db, "lock_timeout", timeout.String())
					}
					return nil
				}
			}
			return fmt.Errorf("database backup %s is not configured", name)
		}); err != nil {
			return err
		}
		fmt.Fprintf(out, "Set database backup %s to %s consistency.\n", name, *consistency)
		return nil
	case "remove":
		if len(args) != 2 || !nameOK(args[1]) {
			return errors.New("use database remove NAME")
		}
		name := args[1]
		config, err := readConfig(configPath)
		if err != nil {
			return err
		}
		found := false
		for _, job := range config.Jobs {
			if job.Name == name && job.Database != nil {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("database backup %s is not configured", name)
		}
		if err := editConfigYAML(configPath, func(root *yaml.Node) error {
			jobs := yamlField(root, "backups")
			if jobs == nil || jobs.Kind != yaml.SequenceNode {
				return errors.New("backups must be a YAML list")
			}
			for i, job := range jobs.Content {
				if field := yamlField(job, "name"); field != nil && field.Value == name {
					jobs.Content = append(jobs.Content[:i], jobs.Content[i+1:]...)
					return nil
				}
			}
			return errors.New("database backup changed while editing; retry")
		}); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed database backup %s. Existing snapshots remain available until retention expires.\n", name)
		return nil
	default:
		return fmt.Errorf("unknown database command %q", strings.TrimSpace(args[0]))
	}
}

// checkBinlogs opens only local archive inputs. Never contact the database,
// acquire a repository lock or write a recovery point for this diagnostic.
func checkBinlogs(ctx context.Context, configPath string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("use database check-binlogs JOB")
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	for _, job := range c.Jobs {
		if job.Name != args[0] {
			continue
		}
		if job.Database == nil || job.Database.PITRBase == "" {
			return errors.New("this job has no coordinated baseline and binlog directory; a normal SQL export cannot establish a recovery position")
		}
		members, index, err := sqlbackup.PlanArchive(ctx, *job.Database)
		if err != nil {
			return err
		}
		cutoff, err := sqlbackup.ArchiveCutoff(index)
		if err != nil {
			return err
		}
		if err := sqlbackup.CheckArchive(ctx, members); err != nil {
			return err
		}
		fmt.Fprintf(out, "Checked %s baseline coordinates and %d closed logs (%s through %s), CRC32 valid. Recovery cutoff %s. Active log excluded.\n", job.Name, len(members)-1, members[1].Name, members[len(members)-1].Name, cutoff.Format(time.RFC3339))
		fmt.Fprintln(out, "Binary logs cover the entire server. Confirm the baseline came from the same dedicated instance and test a restore before relying on it.")
		if time.Since(cutoff) > 24*time.Hour {
			fmt.Fprintln(out, "Warning: the last closed log is more than 24 hours old.")
		}
		return nil
	}
	return fmt.Errorf("unknown backup job %q", args[0])
}
