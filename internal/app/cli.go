// Package app wires the CLI to the repository, backup and maintenance engines.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/sqlbackup"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Version is set to the release tag when building published archives.
var Version = "0.1.11"

const usage = ` - encrypted incremental backups

sovrel [--config FILE] [--debug] [--identity OFFLINE_PRIVATE --fingerprint ID] COMMAND
  keygen --private FILE --public FILE     generate an offline recovery identity
  config-get FIELD                      print a configured setup value
  setup                                 interactively configure and initialize
  init [--wizard]                        initialize; guide first-time setup
  source add PATH [--job NAME] [--name NAME]  add a directory to a backup
  source remove PATH [--job NAME]         stop backing up a directory
  source exclude PATH [--job NAME] [--name NAME]  exclude a path or pattern
  source list                            list configured directories
  backup files --path DIR [--dry-run]     save a directory and back up its job
  backup list | backup add DIR | backup remove DIR  manage backup paths
  backup [JOB | --all] [--dry-run] [--workers N]  back up, verify and rotate
  snapshots                              list committed snapshots
  restore [latest | SNAPSHOT] --to DIR [--path PATH]  restore to a fresh directory
  restore list                          list available snapshots
  verify [--full]                        scheduled check or full remote read
  prune [--dry-run | --apply]            preview or apply retention
  status                                 report verification state, latest snapshots
  unlock --token OWNER                   release a confirmed abandoned operation
  update [--check | --yes | --rollback]  install a signed newer release
  uninstall [--purge-local --yes]        remove the installed application
  version                                display the binary version

Use --workers N (1-16) with backup, restore, verify, prune, status or snapshots.
SOVREL_WORKERS sets the default for these commands; the built-in default is 4.
`

func Run(ctx context.Context, args []string, out, log io.Writer) (err error) {
	journal := newRunLog(log)
	defer func() {
		if err != nil {
			journal.errorf("%v", err)
		}
	}()
	global := flag.NewFlagSet("sovrel", flag.ContinueOnError)
	global.SetOutput(log)
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintf(out, "sovrel %s\n", Version)
		return nil
	}
	defaultConfig := os.Getenv("SOVREL_CONFIG")
	if defaultConfig == "" {
		defaultConfig = "config.yaml"
		if executable, e := os.Executable(); e == nil {
			installed := ""
			switch executable {
			case "/usr/local/bin/sovrel":
				installed = "/etc/sovrel/config.yaml"
			case "/volume1/sovrel-admin/bin/sovrel":
				installed = "/volume1/sovrel-admin/config.yaml"
			}
			if installed != "" {
				defaultConfig = installed
			}
		}
	}
	file := global.String("config", defaultConfig, "configuration YAML")
	global.BoolVar(&journal.debug, "debug", journal.debug, "show detailed operational logs")
	identity := global.String("identity", "", "offline private recovery key")
	fingerprint := global.String("fingerprint", "", "repository fingerprint from the offline kit")
	global.Usage = func() { fmt.Fprintf(out, "sovrel %s%s", Version, usage) }
	if err = global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	a := global.Args()
	if len(a) == 0 {
		global.Usage()
		return nil
	}
	cmd := a[0]
	args = a[1:]
	if cmd == "backup" && len(args) > 0 {
		switch args[0] {
		case "list", "add", "remove", "exclude":
			return runSource(*file, args, out, log)
		}
	}
	if cmd == "restore" && len(args) > 0 && args[0] == "list" {
		cmd, args = "snapshots", args[1:]
	}
	switch cmd {
	case "help":
		global.Usage()
		return nil
	case "version", "--version":
		fmt.Fprintf(out, "sovrel %s\n", Version)
		return nil
	case "setup":
		if len(args) != 0 {
			return errors.New("setup does not accept arguments")
		}
		journal.info("Starting setup assistant...")
		return runSetup(ctx, os.Stdin, out, *file)
	case "source":
		journal.debugf("Managing sources in %q", *file)
		return runSource(*file, args, out, log)
	case "init":
		if len(args) == 1 && args[0] == "--wizard" {
			journal.info("Starting setup assistant...")
			return runSetup(ctx, os.Stdin, out, *file)
		}
		if len(args) == 0 {
			if layout, e := installedSetupLayout(); e == nil && *file == layout.config {
				if _, e = os.Lstat(layout.vault); errors.Is(e, os.ErrNotExist) {
					if configured, e := readConfig(*file); errors.Is(e, os.ErrNotExist) || (e == nil && configured.Repository.LocalPath == "" && (configured.Repository.Bucket == "" || configured.Repository.Bucket == "change-me")) {
						return runSetup(ctx, os.Stdin, out, *file)
					}
				}
			}
		}
	case "update":
		return runUpdate(ctx, args, os.Stdin, out)
	case "uninstall":
		return runUninstall(ctx, args, out, log)
	case "keygen":
		f := flag.NewFlagSet(cmd, flag.ContinueOnError)
		f.SetOutput(log)
		priv := f.String("private", "", "new private identity path")
		pub := f.String("public", "", "new public recipient path")
		if err = f.Parse(args); err != nil {
			return err
		}
		if *priv == "" || *pub == "" || f.NArg() != 0 {
			return errors.New("keygen requires --private FILE --public FILE")
		}
		return vault.Keygen(*priv, *pub)
	case "config-get":
		if len(args) != 1 {
			return errors.New("config-get requires one field")
		}
		c, e := readConfig(*file)
		if e != nil {
			return e
		}
		var value string
		switch args[0] {
		case "cache_dir":
			value = c.CacheDir
		case "local_vault":
			value = c.LocalVault
		case "secret_file":
			value = c.SecretFile
		case "secret_mode":
			value = c.SecretMode
		case "recovery_public_key":
			value = c.PublicKey
		case "repository_bucket":
			value = c.Repository.Bucket
		case "repository_local_path":
			value = c.Repository.LocalPath
		case "repository_has_credentials":
			value = fmt.Sprint(c.Repository.AccessKeyID != "")
		default:
			return fmt.Errorf("unknown config field %q", args[0])
		}
		fmt.Fprintln(out, value)
		return nil
	}
	var backupPaths []string
	if cmd == "backup" {
		backupPaths, args, err = extractBackupPaths(args)
		if err != nil {
			return err
		}
		if len(backupPaths) > 0 && len(args) > 0 && args[0] == "files" {
			args = args[1:]
		}
	}
	// Accept both 'backup NAME --dry-run' and 'backup --dry-run NAME'.
	pos := ""
	if (cmd == "backup" || cmd == "restore") && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos = args[0]
		args = args[1:]
	}
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.SetOutput(log)
	flags.BoolVar(&journal.debug, "debug", journal.debug, "show detailed operational logs")
	var all, dry, full, apply, latest bool
	workers := parallel.DefaultWorkers
	var dest, selection, token, backupJob, restoreJob string
	parallelCommand := cmd == "backup" || cmd == "restore" || cmd == "verify" || cmd == "prune" || cmd == "status" || cmd == "snapshots"
	if parallelCommand {
		if value := os.Getenv("SOVREL_WORKERS"); value != "" {
			workers, err = strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid SOVREL_WORKERS %q: %w", value, err)
			}
		}
		flags.IntVar(&workers, "workers", workers, "concurrent repository operations (1-16; default 4)")
	}
	switch cmd {
	case "backup":
		flags.BoolVar(&all, "all", false, "all configured jobs")
		flags.BoolVar(&dry, "dry-run", false, "preview source selection without S3")
		flags.StringVar(&backupJob, "job", "", "file backup to extend with --path")
	case "restore":
		flags.StringVar(&dest, "to", "", "destination")
		flags.StringVar(&selection, "path", "", "path or directory in the snapshot")
		flags.StringVar(&restoreJob, "job", "", "backup name for latest snapshot selection")
		flags.BoolVar(&latest, "latest", false, "restore the latest matching snapshot")
	case "verify":
		flags.BoolVar(&full, "full", false, "read all repository objects")
	case "prune":
		flags.BoolVar(&apply, "apply", false, "apply retention")
		flags.BoolVar(&dry, "dry-run", false, "preview retention")
	case "unlock":
		flags.StringVar(&token, "token", "", "abandoned owner token")
	case "init", "status", "snapshots":
	default:
		return fmt.Errorf("unknown command %q; run sovrel help", cmd)
	}
	if err = flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 1 && pos == "" && (cmd == "backup" || cmd == "restore") {
		pos = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if cmd == "backup" && len(backupPaths) > 0 && pos == "files" {
		pos = ""
	}
	if cmd == "backup" && backupJob != "" {
		if pos != "" && pos != backupJob {
			return errors.New("choose one backup job")
		}
		pos = backupJob
	}
	if cmd == "backup" && len(backupPaths) > 0 && all {
		return errors.New("--path and --all cannot be combined")
	}
	if cmd == "restore" && dest == "" {
		return errors.New("restore requires --to DIR; use restore list to see snapshots")
	}
	if cmd == "restore" && (pos == "latest" || pos == "") {
		latest, pos = true, ""
	} else if cmd == "restore" && latest {
		return errors.New("choose a snapshot ID or --latest")
	}
	if dry && apply {
		return errors.New("--dry-run and --apply cannot be combined")
	}
	if parallelCommand && (workers < 1 || workers > 16) {
		return errors.New("workers must be between 1 and 16")
	}
	if (*identity == "") != (*fingerprint == "") {
		return errors.New("offline recovery needs both --identity and --fingerprint")
	}
	if *identity != "" && (cmd == "init" || cmd == "backup" || cmd == "prune" || cmd == "unlock") {
		return errors.New("offline recovery supports snapshots, restore, verify and status")
	}
	c, err := readConfig(*file)
	if err != nil {
		return err
	}
	if cmd == "backup" && len(backupPaths) > 0 {
		if *identity != "" {
			return errors.New("offline recovery cannot back up paths")
		}
		pos, c, err = prepareBackupPaths(ctx, *file, c, backupPaths, pos, dry, workers, out, log)
		if err != nil {
			return err
		}
		if dry {
			return nil
		}
		journal.info("Backing up job %s with %d configured source%s.", pos, len(fileJob(c, pos).Roots), pluralSuffix(int64(len(fileJob(c, pos).Roots))))
	}
	if cmd == "backup" && len(backupPaths) == 0 && pos == "" {
		all = true
	}
	if cmd == "backup" && all && pos != "" {
		return errors.New("choose one backup job or --all")
	}
	journal.protect(c)
	journal.debugf("Command %s; loaded configuration %q", cmd, *file)
	journal.debugf("Configuration ready: host=%q, jobs=%d", c.Host, len(c.Jobs))
	opt := c.options(*file)
	if parallelCommand {
		opt.Workers = workers
		journal.debugf("Using %d repository workers", workers)
	}
	opt.Dump = sqlbackup.Dump
	if journal.debug {
		opt.Debug = func(message string) { journal.debugf("%s", message) }
	}
	var jobs []model.Job
	if cmd == "backup" {
		for _, j := range c.Jobs {
			if all || j.Name == pos {
				jobs = append(jobs, j)
			}
		}
		if len(jobs) == 0 {
			return fmt.Errorf("no configured job matches %q", pos)
		}
		if dry {
			for _, j := range jobs {
				if j.Database != nil {
					fmt.Fprintf(out, "database %s: %s %s\n", j.Name, j.Database.Engine, j.Database.Name)
					continue
				}
				if err = engine.Preview(ctx, opt, j, out); err != nil {
					return err
				}
			}
			return nil
		}
	}
	if cmd == "backup" && !dry {
		journal.info("Checking repository access and backup lock...")
	}
	journal.debugf("Connecting to repository...")
	s, err := store.New(ctx, c.Repository)
	if err != nil {
		return err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	var v *vault.Vault
	if cmd == "init" {
		if c.PublicKey == "" || c.SecretFile == "" || c.LocalVault == "" {
			return errors.New("init requires recovery_public_key, local_vault and secret_file")
		}
		journal.info("Initializing repository...")
		v, err = vault.Init(ctx, s, c.LocalVault, c.SecretFile, c.PublicKey, c.SecretMode == "phrase")
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "repository fingerprint: %s\nKeep this fingerprint with the offline private identity.\n", v.Fingerprint())
		journal.info("Repository initialized.")
		return nil
	}
	journal.debugf("Opening local vault...")
	if *identity != "" {
		v, err = vault.Recover(ctx, s, *identity, *fingerprint)
	} else {
		v, err = vault.Load(c.LocalVault, c.SecretFile)
	}
	if err != nil {
		return err
	}
	if err = vault.Validate(ctx, s, v); err != nil {
		return err
	}
	journal.debugf("Repository identity verified.")
	if cmd == "unlock" {
		return unlock(ctx, s, v, token)
	}
	// A single CAS-protected lock also prevents prune racing a reader on another host.
	journal.debugf("Acquiring repository lock...")
	release, err := acquire(ctx, s, v, c.Host, cmd)
	if err != nil {
		return err
	}
	defer func() {
		if e := release(); e != nil {
			err = errors.Join(err, fmt.Errorf("release repository lock: %w", e))
		} else {
			journal.debugf("Repository lock released.")
		}
	}()
	cache := filepath.Join(c.CacheDir, v.Fingerprint())
	if err = os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	opt.CacheDir = cache
	if cmd == "verify" {
		return maint.Verify(ctx, s, v, cache, c.VerifyDays, full, workers)
	}
	if cmd == "restore" {
		selection, restoreJob, err = resolveRestorePath(c, selection, restoreJob)
		if err != nil {
			return err
		}
		if latest {
			var chosen model.Snapshot
			chosen, err = findLatestSnapshot(ctx, s, v, c.Host, *identity != "", restoreJob, selection, workers)
			if err != nil {
				return err
			}
			pos = chosen.ID
			journal.info("Restoring %s backup from %s (snapshot %s).", chosen.Job, chosen.Created.Local().Format("2006-01-02 15:04:05 MST"), pos)
		} else if restoreJob != "" {
			chosen, e := engine.ReadSnapshot(ctx, s, v, pos)
			if e != nil {
				return e
			}
			if chosen.Job != restoreJob {
				return fmt.Errorf("snapshot %s belongs to backup %s, not %s", pos, chosen.Job, restoreJob)
			}
		}
		journal.info("Restoring into %s...", dest)
		return maint.Restore(ctx, s, v, pos, selection, dest, workers)
	}
	if cmd == "status" {
		return maint.Status(ctx, s, v, cache, out, workers)
	}
	if cmd == "snapshots" {
		snaps, e := engine.ListSnapshots(ctx, s, v, workers)
		if e != nil {
			return e
		}
		sort.Slice(snaps, func(i, j int) bool { return snaps[i].Created.After(snaps[j].Created) })

		for _, snap := range snaps {

			fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", snap.ID, snap.Created.UTC().Format(time.RFC3339), snap.Host, snap.Job)
		}
		return nil
	}
	retention := make(map[string]int)
	if cmd == "prune" {
		for _, j := range c.Jobs {
			retention[j.Name] = j.RetentionDays
		}
		if apply {
			verified := store.NewMetadataCache(s, 64<<20)
			if err = maint.Verify(ctx, verified, v, cache, c.VerifyDays, false, workers); err != nil {
				return err
			}
			return maint.Prune(ctx, verified, v, c.Host, retention, true, out, workers)
		}
		return maint.Prune(ctx, s, v, c.Host, retention, false, out, workers)
	}
	var failures []error
	for _, j := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var count, total int64
		if j.Database != nil {
			journal.info("Preparing database backup %s...", j.Name)
		} else {
			journal.info("Indexing sources for %s...", j.Name)
			var estimateErr error
			count, total, estimateErr = engine.Estimate(ctx, opt, j)
			if estimateErr != nil {
				journal.warn("Size estimate unavailable: %v", estimateErr)
			} else {
				journal.info("Index complete: %d file%s, about %s.", count, pluralSuffix(count), readableBytes(total))
			}
		}
		journal.info("Preparing cache and backing up %s...", j.Name)
		progress := newBackupProgress(log, j.Name, count, total)
		progress.redact = journal.redact
		progress.logLine = journal.info
		journal.progress = progress
		opt.Progress = progress.update
		snap, stats, e := engine.Backup(ctx, s, v, opt, j)
		progress.finish(e == nil, stats)
		journal.progress = nil
		if e != nil {
			msg := fmt.Errorf("%s: %w", j.Name, e)
			journal.warn("Backup %s stopped: %v", j.Name, e)
			failures = append(failures, msg)
			continue
		}
		retention[j.Name] = j.RetentionDays
		journal.info("Snapshot saved: %s (%d file%s, %s read, %s reused, %s uploaded, %s verified).", snap.ID, stats.Files, pluralSuffix(stats.Files), readableBytes(stats.ReadBytes), readableBytes(stats.ReusedBytes), readableBytes(stats.UploadedBytes), readableBytes(stats.VerifiedBytes))
		if e = json.NewEncoder(out).Encode(struct {
			Job, Snapshot string
			Stats         model.Stats
		}{j.Name, snap.ID, stats}); e != nil {
			return e
		}
	}
	journal.info("Verifying repository...")
	verified := store.NewMetadataCache(s, 64<<20)
	if e := maint.Verify(ctx, verified, v, cache, c.VerifyDays, false, workers); e != nil {
		failures = append(failures, e)
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	journal.info("Applying retention policy...")
	if err := maint.Prune(ctx, verified, v, c.Host, retention, true, out, workers); err != nil {
		return err
	}
	journal.info("Backup completed successfully.")
	return nil
}
