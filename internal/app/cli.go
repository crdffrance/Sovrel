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
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/update"
	"sovrel.local/sovrel/internal/vault"
)

// Version is set to the release tag when building published archives.
var Version = "1.1.1"

// DefaultConfigPath is shared by the CLI and the desktop application.
func DefaultConfigPath() string {
	if windowsInstalledElevatedGUI() {
		if layout, err := installedSetupLayout(); err == nil {
			return layout.config
		}
	}
	if value := os.Getenv("SOVREL_CONFIG"); value != "" {
		return value
	}
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		if home, err := os.UserHomeDir(); err == nil {
			personal := filepath.Join(home, ".local", "share", "sovrel", "config.yaml")
			if info, err := os.Lstat(personal); (err == nil && info.Mode().IsRegular()) || PlanRemoved(personal) {
				return personal
			}
		}
	}
	if layout, err := installedSetupLayout(); err == nil {
		return layout.config
	}
	if executable, err := os.Executable(); err == nil {
		switch executable {
		case macProtectedCLI:
			if runtime.GOOS == "darwin" && os.Geteuid() == 0 {
				return macSystemConfig
			}
		case "/usr/local/bin/sovrel":
			if runtime.GOOS == "darwin" {
				return macDesktopConfig
			}
			return "/etc/sovrel/config.yaml"
		case "/volume1/sovrel-admin/bin/sovrel":
			return "/volume1/sovrel-admin/config.yaml"
		}
	}
	return "config.yaml"
}

const usage = ` - incremental backups

sovrel [--config FILE] [--plan NAME] [--debug] [--phrase-file FILE | --identity PRIVATE --fingerprint ID] COMMAND
  --read-only                            offline local snapshots or restore with a phrase or kit
  plan list | create NAME | recover NAME [--kit DIR]
                                          manage independent backup plans
  keygen --private FILE --public FILE     generate an offline recovery identity
  search TEXT [--all-plans]             find files across restore points
  audit                                 verify and show recent local operations
  template export                       print portable automation settings
  template import FILE [--apply]        preview or apply automation settings
  config-get FIELD                      print a configured setup value
  rescue [--from DIR] [--to NEW_DIR]    restore a disconnected local backup without a profile
  setup [--recover [--kit DIR]]         configure or recover an installed repository
  init [--wizard]                        initialize; guide first-time setup
  secret convert                        unlock the local vault with a phrase
  recovery enable-phrase                allow offline restore with the existing phrase
  config simplify                       convert grouped file jobs to one path per backup
  config encryption aes-256-gcm|xchacha20-poly1305|off
  config skip-locked-files on|off       set the plan's policy for locked files
                                          choose cipher before repository init
  backup files --path DIR [-n NAME] [--exclude PATTERNS] [--configure]
  backup files --all                    back up every configured directory
  list files                            show backup names and their paths
  delete files --path DIR | --name NAME remove a configured directory
  restore files --name NAME --path DEST [--latest | --snapshot ID]
  source add PATH [--job NAME] [--name NAME]  add a directory to a backup
  source remove PATH [--job NAME]         stop backing up a directory
  source exclude PATH [--job NAME] [--name NAME]  exclude a path or pattern
  source list                            list configured directories
  capture add NAME KIND [SOURCE] | list | remove NAME  inventory, image, docker-volume or proxmox-vm
  database replay --from DIR --until RFC3339 --to FILE  build offline point-in-time SQL
  database discover ENGINE              list local application databases
  database check-binlogs JOB            check a recovery chain locally without exporting
  backup --binlogs [--dry-run]          archive closed binlogs for PITR jobs only
  database list | add [OPTIONS] NAME | set [OPTIONS] NAME | remove NAME  manage SQL jobs
  backup list | backup add DIR | backup remove DIR  manage backup paths
  backup [JOB | --all] [--dry-run] [--estimate] [--workers N]
  backup JOB --resume-sql               transfer a completed staged SQL export
                                          back up without repository maintenance
  agent control [all|schedules|immediate|discovery|protection|updates|tables|explore|omissions on|off]  inspect or change local grants
  agent control details on|off           share or revoke full paths, SQL names and read-only browsing
  agent control names off|on|full        hide sources, share names or share absolute source paths
  agent control label PLAN NUMBER LABEL|--clear  set or remove a shared display label
  agent pair [--monitor | --manage]     enable controls by default, monitor only or add folder aliases
  agent connection [--test | --reconcile] | permissions | unpair
  agent run [--all] | status | schedule | enable [--user sovrel|root] | disable | secure
                                          schedule backup, verification and retention
  agent migrate [--dry-run | --apply]     preview or migrate a stopped Linux system agent to root
  daemon ...                            alias for agent
  snapshots                              list committed snapshots
  mount SNAPSHOT --to DIR                browse a read-only volume under DIR
  --replica snapshots | --replica restore SNAPSHOT --to DIR  read the second copy
  restore [latest | SNAPSHOT] --to DIR [--path PATH]  restore or resume in DIR
  restore SNAPSHOT --to DIR [--include-glob PATTERN] [--exclude-glob PATTERN] [--preview]
  restore SNAPSHOT --to DIR --paths-json '["a","b"]' restore selected paths together
  restore ID --path FILE --save-as ABSOLUTE_FILE [--keep-both]  save a single file safely
  restore list                          list available snapshots
  restore browse [ID|latest] [--job NAME] [--path DIR] [--recursive]  inspect archived files and folders
  restore ID --to DIR --restore-metadata  apply captured access rules and extended attributes
  verify --reconcile [--accept-loss TOKEN] review or acknowledge missing history
  verify --repair-preview | --repair      preview or repair from the second copy
  verify --disaster-drill [--second-copy] restore without the local vault or cache
  verify [--full] [--restore-test | --restore-drill | --restore-drill-sql]  verify packs and test recovery
  retention show | set | pin | unpin    manage restore-point retention
  retention pause | resume              suspend or resume future cleanup for this plan
  retention acknowledge SNAPSHOT        release an inspected change alert
  prune [--dry-run | --apply]            preview or apply retention
  config compression auto|balanced|off  choose the compression profile
  replica test-remote | add-remote --provider TYPE --profile FILE --prefix DIR
  replica sync [--workers N]             verify and copy history to a second store
  replica verify [--expect SNAPSHOT]      verify the replica without writing to it
  status [--local]                       repository status or local agent state only
  unlock --token OWNER                   release a confirmed abandoned operation
  update [--check | --yes | --rollback] [--channel stable|preview]
                                          install a signed newer release
  uninstall [--keep-data]               remove the application and local keys
  benchmark [--files N] [--workers N] [--repository] [--json]  benchmark a disposable local repository
  version                                display the binary version

Use --workers N (1-16) with backup, restore, verify, prune, status or snapshots.
Backup skips files that stay locked and reports a partial snapshot by default.
Use backup --skip-locked-files=false to require those files for one run.
SOVREL_WORKERS sets the default for these commands; the built-in default is 4.
`

func Run(ctx context.Context, args []string, out, log io.Writer) (err error) {
	defer prepareTerminal(out)()
	defer prepareTerminal(log)()
	journal := newRunLog(log)
	journal.feed = attachCLI(ctx)
	if journal.feed != nil {
		defer func() { journal.feed.finish(err) }()
	}
	defer func() {
		switch err.(type) {
		case PartialBackupError, maint.PartialRestoreError:
			journal.warn("%v", err)
		default:
			if err != nil && !errors.Is(err, errAgentRestart) && !(isScheduledTask(ctx) && errors.Is(err, ErrRepositoryBusy)) {
				journal.errorf("%v", err)
			}
		}
	}()
	global := flag.NewFlagSet("sovrel", flag.ContinueOnError)
	global.SetOutput(log)
	if len(args) == 1 && args[0] == "--console-protocol" {
		fmt.Fprintln(out, update.AgentProtocol)
		return nil
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintf(out, "sovrel %s\n", Version)
		return nil
	}
	defaultConfig := DefaultConfigPath()
	file := global.String("config", defaultConfig, "configuration YAML")
	planName := global.String("plan", "default", "independent backup plan")
	global.BoolVar(&journal.debug, "debug", journal.debug, "show detailed operational logs")
	readOnly := global.Bool("read-only", false, "read an offline local repository without writing a lock")
	fromReplica := global.Bool("replica", false, "read only from the configured second copy")
	identity := global.String("identity", "", "offline private recovery key")
	fingerprint := global.String("fingerprint", "", "repository fingerprint from the offline kit")
	phraseFile := global.String("phrase-file", "", "original phrase in a private file for offline recovery")
	global.Usage = func() { fmt.Fprint(out, modeFor(out).colors.help()) }
	if err = global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	baseConfig := *file
	if *planName != "default" {
		*file, err = PlanConfigPath(baseConfig, *planName)
		if err != nil {
			return err
		}
	}
	a := global.Args()
	if len(a) == 0 {
		global.Usage()
		return nil
	}
	cmd := a[0]
	if *readOnly && (*fromReplica || (cmd != "snapshots" && cmd != "restore") || (*identity == "" && *phraseFile == "")) {
		return errors.New("--read-only requires offline recovery credentials and supports only snapshots and restore")
	}
	if *fromReplica && cmd != "snapshots" && cmd != "restore" && cmd != "mount" {
		return errors.New("--replica supports only snapshots, restore and mount")
	}
	args = a[1:]
	if err = validatePrivilegedOperationConfig(baseConfig, *file, cmd, args); err != nil {
		return err
	}
	if cmd == "benchmark" {
		if *identity != "" || *fingerprint != "" || *phraseFile != "" {
			return errors.New("benchmark does not accept recovery credentials")
		}
		return benchmark(ctx, *file, args, out, log)
	}
	if cmd == "rescue" {
		invalid := false
		global.Visit(func(f *flag.Flag) {
			if f.Name != "debug" {
				invalid = true
			}
		})
		if invalid {
			return errors.New("rescue uses its own offline prompts. Run sovrel rescue without profile or credential flags")
		}
		return runRescue(ctx, args, os.Stdin, out, journal)
	}
	if cmd == "capture" {
		if *identity != "" || *phraseFile != "" || *fingerprint != "" {
			return errors.New("capture settings require a local plan")
		}
		return configureCapture(*file, args, out)
	}
	restoreFilesMode := false
	if cmd == "retention" || cmd == "config" && len(args) > 0 && args[0] == "compression" {
		if *identity != "" || *fingerprint != "" || *phraseFile != "" {
			return errors.New("maintenance settings use the installed local vault")
		}
		if cmd == "retention" {
			return runRetention(ctx, *file, args, out, log)
		}
		return runCompressionConfig(*file, args[1:], out)
	}
	if cmd == "config" && len(args) == 1 && args[0] == "simplify" {
		return simplifyConfig(*file, out)
	}
	if cmd == "config" && len(args) > 0 && args[0] == "encryption" {
		return runEncryptionConfig(*file, args[1:], out)
	}
	if cmd == "config" && len(args) > 0 && args[0] == "skip-locked-files" {
		return runSkipLockedFilesConfig(*file, args[1:], out)
	}
	if cmd == "list" && len(args) == 1 && isFilesCommand(args[0]) {
		return runListFiles(*file, out)
	}
	if cmd == "delete" && len(args) > 0 && isFilesCommand(args[0]) {
		return runDeleteFiles(*file, args[1:], out, log)
	}
	if cmd == "backup" && len(args) > 0 {
		switch args[0] {
		case "list":
			if len(args) != 1 {
				return errors.New("backup list does not accept arguments")
			}
			return runListFiles(*file, out)
		case "add", "remove", "exclude":
			return runSource(*file, args, out, log)
		}
	}
	browse := cmd == "restore" && len(args) > 0 && args[0] == "browse"
	var recursive bool
	if browse || cmd == "restore" && len(args) > 0 && args[0] == "list" {
		cmd, args = "snapshots", args[1:]
	} else if cmd == "restore" && len(args) > 0 && isFilesCommand(args[0]) {
		restoreFilesMode = true
		args, err = rewriteRestoreFilesArgs(args[1:], log)
		if err != nil {
			return err
		}
	}
	switch cmd {
	case "plan":
		if *planName != "default" {
			return errors.New("plan management does not accept --plan")
		}
		if len(args) == 1 && args[0] == "list" {
			plans, err := ListPlanInfo(baseConfig)
			if err != nil {
				return err
			}
			fmt.Fprintln(out, "PLAN\tDESTINATION\tSOURCES\tSCHEDULE\tSTATE\tLAST SCHEDULED BACKUP")
			for _, plan := range plans {
				last := "never"
				if !plan.LastSuccess.IsZero() {
					last = plan.LastSuccess.In(time.Local).Format(time.RFC3339)
				}
				state := "agent stopped"
				if plan.NeedsSetup {
					state = "needs setup"
				} else if plan.LastError != "" {
					state = "needs attention"
				} else if plan.Running {
					state = "agent running"
				}
				fmt.Fprintf(out, "%s\t%s\t%d\t%s\t%s\t%s\n", plan.Name, plan.Destination, plan.Sources, plan.Schedule, state, last)
			}
			return nil
		}
		if len(args) == 2 && args[0] == "create" {
			layout, err := installedSetupLayout()
			if err != nil {
				return err
			}
			if filepath.Clean(baseConfig) != filepath.Clean(layout.config) {
				return errors.New("plan create requires the installed configuration")
			}
			if _, err := readConfig(baseConfig); err != nil && !PlanRemoved(baseConfig) {
				return fmt.Errorf("initialize the default plan first: %w", err)
			}
			layout, err = planLayout(layout, args[1])
			if err != nil {
				return err
			}
			if PlanRemoved(layout.config) {
				return errors.New("this plan was removed; choose a different plan name")
			}
			if err := preparePlanIdentity(layout); err != nil {
				return err
			}
			return runSetupWithLayout(ctx, os.Stdin, out, layout)
		}
		if len(args) >= 2 && args[0] == "recover" {
			layout, err := installedSetupLayout()
			if err != nil {
				return err
			}
			if filepath.Clean(baseConfig) != filepath.Clean(layout.config) {
				return errors.New("plan recover requires the installed configuration")
			}
			layout, err = planLayout(layout, args[1])
			if err != nil {
				return err
			}
			if len(args) == 4 && args[2] == "--kit" {
				if !filepath.IsAbs(args[3]) {
					return errors.New("recovery kit path must be absolute")
				}
				layout.kit = filepath.Clean(args[3])
			} else if len(args) != 2 {
				return errors.New("use plan recover NAME [--kit DIR]")
			}
			return runSetupMode(ctx, os.Stdin, out, layout, true)
		}
		return errors.New("use plan list, plan create NAME, or plan recover NAME [--kit DIR]")
	case "help":
		global.Usage()
		return nil
	case "version", "--version":
		fmt.Fprintf(out, "sovrel %s\n", Version)
		return nil
	case "setup":
		if *planName != "default" {
			return errors.New("use plan create NAME or plan recover NAME [--kit DIR]")
		}
		if len(args) > 0 && args[0] == "--recover" {
			f := flag.NewFlagSet("setup --recover", flag.ContinueOnError)
			f.SetOutput(log)
			kit := f.String("kit", "", "offline recovery kit directory")
			if err := f.Parse(args[1:]); err != nil {
				return err
			}
			if f.NArg() != 0 {
				return errors.New("setup --recover accepts only --kit DIR")
			}
			journal.info("Starting repository recovery assistant...")
			return runRecover(ctx, os.Stdin, out, *file, *kit)
		}
		if len(args) != 0 {
			return errors.New("setup accepts only --recover")
		}
		journal.info("Starting setup assistant...")
		return runSetup(ctx, os.Stdin, out, *file)
	case "secret":
		if len(args) != 1 || args[0] != "convert" {
			return errors.New("use secret convert to unlock the local vault with a phrase")
		}
		if *identity != "" || *fingerprint != "" || *phraseFile != "" {
			return errors.New("secret conversion uses the installed local vault")
		}
		return runSecretConvert(ctx, *file, os.Stdin, out)
	case "recovery":
		if len(args) != 1 || args[0] != "enable-phrase" {
			return errors.New("use recovery enable-phrase")
		}
		if *identity != "" || *fingerprint != "" || *phraseFile != "" {
			return errors.New("phrase enrollment uses the installed local vault")
		}
		return runPhraseEnrollment(ctx, *file, out)
	case "source":
		journal.debugf("Managing sources in %q", *file)
		return runSource(*file, args, out, log)
	case "database":
		if len(args) > 0 && args[0] == "replay" {
			return runReplay(ctx, args[1:], out, log)
		}
		if len(args) > 0 && args[0] == "check-binlogs" {
			return checkBinlogs(ctx, *file, args[1:], out)
		}
		return runDatabase(*file, args, out, log)
	case "mount":
		if *identity != "" || *fingerprint != "" || *phraseFile != "" || len(args) != 3 || args[1] != "--to" {
			return errors.New("use mount SNAPSHOT --to DIR with an installed plan")
		}
		return (DesktopHistory{ConfigPath: *file, FromReplica: *fromReplica}).Mount(ctx, args[0], args[2], func(dir string) { journal.info("Starting read-only volume at %s. Press Ctrl+C to detach.", dir) })
	case "replica":
		if *identity != "" || *fingerprint != "" || *phraseFile != "" {
			return errors.New("replica commands use the local repository identity")
		}
		return runReplica(ctx, *file, args, out, journal)
	case "daemon", "agent":
		if *identity != "" || *fingerprint != "" || *phraseFile != "" {
			return errors.New("daemon commands use the local installed repository identity")
		}
		if *planName != "default" && len(args) > 0 {
			switch args[0] {
			case "pair", "connection", "permissions", "unpair", "control":
				return errors.New("console pairing belongs to the agent profile. Omit --plan and select plans during pairing")
			}
		}
		return runDaemonCommand(ctx, *file, args, out, log)
	case "init":
		if *planName != "default" {
			return errors.New("use plan create NAME to initialize a new plan")
		}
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
	case "key-check":
		f := flag.NewFlagSet(cmd, flag.ContinueOnError)
		f.SetOutput(log)
		local := f.String("vault", "", "existing local vault")
		pub := f.String("public", "", "recovery public key")
		if err = f.Parse(args); err != nil {
			return err
		}
		if *local == "" || *pub == "" || f.NArg() != 0 {
			return errors.New("key-check requires --vault FILE --public FILE")
		}
		return vault.CheckPublicKey(*local, *pub)
	case "search":
		if *identity != "" || *phraseFile != "" {
			return errors.New("search uses configured plans and their local vaults")
		}
		return runSearch(ctx, baseConfig, Plan{Name: *planName, Config: *file}, args, out)
	case "audit":
		if len(args) != 0 {
			return errors.New("audit takes no arguments")
		}
		return showAudit(*file, out)
	case "template":
		return runTemplate(*file, args, out)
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
		case "backup_time":
			value = c.BackupTime
		case "backup_interval":
			value = backupScheduleLabel(c)
		case "verify_interval":
			value = maintenanceScheduleLabel(c.VerifyInterval)
		case "prune_interval":
			value = maintenanceScheduleLabel(c.PruneInterval)
		case "encryption":
			value = c.Encryption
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
	filesOnly := false
	if cmd == "backup" {
		backupPaths, args, err = extractBackupPaths(args)
		if err != nil {
			return err
		}
		if len(args) > 0 && isFilesCommand(args[0]) {
			filesOnly = true
			args = args[1:]
		}
	}
	// Accept both 'backup NAME --dry-run' and 'backup --dry-run NAME'.
	pos := ""
	if (browse || cmd == "backup" || cmd == "restore") && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos = args[0]
		args = args[1:]
	}
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.SetOutput(log)
	flags.BoolVar(&journal.debug, "debug", journal.debug, "show detailed operational logs")
	var repairPreview, repair, disaster, secondCopy bool
	var all, dry, full, apply, latest, configure, estimate, localStatus bool
	var skipLockedFiles, resumeSQL, restoreTest, binlogsOnly bool
	var drill, sqlDrill, restoreMetadata, keepBoth bool
	var saveAs, includeGlob, excludeGlob string
	var previewRestore bool
	workers := parallel.DefaultWorkers
	var reconcile bool
	var acceptance string
	var dest, selection, pathsJSON, token, backupJob, restoreJob, backupInclude, backupExclude string
	parallelCommand := cmd == "backup" || cmd == "restore" || cmd == "verify" || cmd == "prune" || cmd == "status" || cmd == "snapshots"
	if parallelCommand {
		if value := os.Getenv("SOVREL_WORKERS"); value != "" {
			workers, err = strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid SOVREL_WORKERS %q: %w", value, err)
			}
		}
		flags.IntVar(&workers, "workers", workers, "concurrent repository operations (1-16; default 4)")
		flags.IntVar(&workers, "concurrent", workers, "concurrent repository operations (1-16)")
	}
	switch cmd {
	case "backup":
		flags.BoolVar(&all, "all", false, "all configured jobs")
		flags.BoolVar(&dry, "dry-run", false, "preview source selection without S3")
		flags.BoolVar(&binlogsOnly, "binlogs", false, "only configured point-in-time recovery jobs, without a new SQL export")
		flags.BoolVar(&resumeSQL, "resume-sql", false, "transfer a completed staged SQL export without exporting again")
		flags.BoolVar(&estimate, "estimate", false, "scan files first for a fresh progress estimate")
		flags.BoolVar(&skipLockedFiles, "skip-locked-files", true, "continue after a source file stays locked")
		flags.BoolVar(&configure, "configure", false, "save the source without running a backup")
		flags.StringVar(&backupJob, "job", "", "file backup to extend with --path")
		flags.StringVar(&backupJob, "name", "", "backup name (optional with --path)")
		flags.StringVar(&backupJob, "n", "", "backup name")
		flags.StringVar(&backupInclude, "include", "", "comma-separated paths or patterns to include")
		flags.StringVar(&backupExclude, "exclude", "", "comma-separated paths or patterns to exclude")
	case "restore":
		flags.Func("include-glob", "match archive paths (use ** for nested files)", restorePattern(&includeGlob))
		flags.Func("exclude-glob", "exclude matching archive paths and their descendants", restorePattern(&excludeGlob))
		flags.BoolVar(&previewRestore, "preview", false, "check the selection without writing files")
		flags.StringVar(&saveAs, "save-as", "", "restore one file to an absolute path without overwriting")
		flags.BoolVar(&keepBoth, "keep-both", false, "use a new name on conflict with --save-as")
		flags.StringVar(&dest, "to", "", "destination")
		flags.StringVar(&selection, "path", "", "path or directory in the snapshot")
		flags.BoolVar(&restoreMetadata, "restore-metadata", false, "apply archived access rules and extended attributes")
		flags.StringVar(&pathsJSON, "paths-json", "", "JSON array of paths to restore together")
		flags.StringVar(&restoreJob, "job", "", "backup name for latest snapshot selection")
		flags.BoolVar(&latest, "latest", false, "restore the latest matching snapshot")
	case "verify":
		flags.BoolVar(&reconcile, "reconcile", false, "review lost history")
		flags.StringVar(&acceptance, "accept-loss", "", "confirm exact inventory after review")
		flags.BoolVar(&drill, "restore-drill", false, "restore and reread the latest point of every configured job")
		flags.BoolVar(&sqlDrill, "restore-drill-sql", false, "also import SQL into disposable offline containers")
		flags.BoolVar(&restoreTest, "restore-test", false, "test a temporary restore for each latest backup")
		flags.BoolVar(&repairPreview, "repair-preview", false, "preview authenticated repairs")
		flags.BoolVar(&repair, "repair", false, "repair from a second copy and verify in full")
		flags.BoolVar(&disaster, "disaster-drill", false, "restore to temporary storage without a local vault")
		flags.BoolVar(&secondCopy, "second-copy", false, "use only the second copy for the disaster drill")
		flags.BoolVar(&full, "full", false, "read all repository objects")
	case "prune":
		flags.BoolVar(&apply, "apply", false, "apply retention")
		flags.BoolVar(&dry, "dry-run", false, "preview retention")
	case "unlock":
		flags.StringVar(&token, "token", "", "abandoned owner token")
	case "status":
		flags.BoolVar(&localStatus, "local", false, "show local agent state without opening the repository")
	case "init", "snapshots":
		if browse {
			flags.StringVar(&selection, "path", "", "directory inside the archive or configured absolute path")
			flags.StringVar(&restoreJob, "job", "", "backup name")
			flags.BoolVar(&recursive, "recursive", false, "include descendants")
		}
	default:
		return fmt.Errorf("unknown command %q; run sovrel help", cmd)
	}
	if err = flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 1 && pos == "" && (browse || cmd == "backup" || cmd == "restore") {
		pos = flags.Arg(0)
	} else if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if cmd == "backup" && len(backupPaths) > 0 && pos == "files" {
		pos = ""
	}
	if cmd == "backup" && filesOnly && filepath.IsAbs(pos) {
		backupPaths, pos = append(backupPaths, pos), ""
	}
	if cmd == "backup" && backupJob != "" {
		if pos != "" && pos != backupJob {
			return errors.New("choose one backup job")
		}
		pos = backupJob
	}
	if binlogsOnly && (all || pos != "" || resumeSQL || filesOnly || configure || len(backupPaths) > 0 || estimate) {
		return errors.New("use backup --binlogs alone or with --dry-run and --workers")
	}
	if resumeSQL && (all || dry || configure || filesOnly || len(backupPaths) > 0 || pos == "") {
		return errors.New("--resume-sql requires one configured locked or best-effort SQL backup")
	}
	if cmd == "backup" && len(backupPaths) > 0 && all {
		return errors.New("--path and --all cannot be combined")
	}
	if cmd == "backup" && configure && (dry || len(backupPaths) == 0) {
		return errors.New("--configure requires --path and cannot be combined with --dry-run")
	}
	if cmd == "backup" && len(backupPaths) == 0 && (backupInclude != "" || backupExclude != "") {
		return errors.New("--include and --exclude require --path DIR")
	}
	if cmd == "backup" && filesOnly && len(backupPaths) == 0 && pos == "" && !all {
		return errors.New("backup files needs --path DIR, --name NAME, or --all")
	}
	filtering := includeGlob != "" || excludeGlob != "" || previewRestore
	if filtering && (selection != "" || pathsJSON != "" || saveAs != "") {
		return errors.New("choose either restore patterns or literal paths")
	}
	if saveAs != "" {
		if dest != "" || pathsJSON != "" || selection == "" || restoreMetadata || !filepath.IsAbs(saveAs) || !validSnapshotID(pos) || latest {
			return errors.New("--save-as requires an explicit snapshot, --path FILE and an absolute output filename without --to or --restore-metadata")
		}
		dest = saveAs
	} else if keepBoth {
		return errors.New("--keep-both requires --save-as")
	}
	if browse && pos != "" && pos != "latest" && !validSnapshotID(pos) {
		return errors.New("use a full snapshot ID or latest with restore browse")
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
	if *phraseFile != "" && (*identity != "" || *fingerprint != "") {
		return errors.New("choose either --phrase-file or the recovery kit")
	}
	offlineRecovery := *identity != "" || *phraseFile != ""
	if localStatus {
		if offlineRecovery || *fromReplica || *readOnly {
			return errors.New("status --local cannot be combined with repository recovery options")
		}
		fmt.Fprintln(out, "scope=local repository_checked=false")
		return daemonStatus(*file, out)
	}
	if offlineRecovery && (cmd == "init" || cmd == "backup" || cmd == "prune" || cmd == "unlock") {
		return errors.New("offline recovery supports snapshots, restore, verify and status")
	}
	c, err := readConfig(*file)
	if err != nil {
		return err
	}
	if err := validateRootOperationState(c); err != nil {
		return err
	}
	switch cmd {
	case "backup", "restore", "verify", "prune":
		gate, e := beginPlanOperation(ctx, *file)
		if e != nil {
			return fmt.Errorf("coordinate with installed updater: %w", e)
		}
		if gate != nil {
			defer gate.Close()
		}
	}
	if acceptance != "" && !reconcile {
		return errors.New("--accept-loss requires --reconcile")
	}
	if reconcile {
		if offlineRecovery || *readOnly || *fromReplica || isScheduledTask(ctx) || repair || repairPreview || full || disaster || drill || sqlDrill || secondCopy || restoreTest {
			return errors.New("use verify --reconcile alone with the local primary profile")
		}
		full = true
	}
	if secondCopy && !disaster || disaster && (repair || repairPreview || full || restoreTest || drill || sqlDrill) || repairPreview && (repair || full || restoreTest || drill || sqlDrill) || offlineRecovery && (repair || repairPreview) {
		return errors.New("choose one verification or recovery mode; repair requires the local vault")
	}
	if (cmd == "restore" || browse) && !offlineRecovery {
		c.Jobs = restoreCatalog(*file, c)
	}
	if cmd == "restore" && restoreFilesMode && selection != "" {
		if restoreJob == "" {
			return errors.New("restore files --include requires --name NAME")
		}
		job := fileJob(c, restoreJob)
		if job.Name == "" {
			return fmt.Errorf("no configured file backup named %s", restoreJob)
		}
		if len(job.Roots) != 1 {
			return errors.New("restore files --include needs a single-path backup; run config simplify or use restore SNAPSHOT --path ARCHIVE_PATH")
		}
		relative := strings.TrimPrefix(selection, "./")
		selection = job.Roots[0].Name
		if relative != "" && relative != "." {
			selection += "/" + relative
		}
	}
	if cmd == "backup" && !dry && !configure {
		writer, e := reserveBackup(ctx, c.CacheDir)
		if e != nil {
			return e
		}
		defer writer.Close()
	}
	if cmd == "backup" && filesOnly && all && !dry {
		for _, job := range c.Jobs {
			if job.Database == nil && job.Capture == nil && job.Path == "" {
				if err := simplifyConfig(*file, out); err != nil {
					return err
				}
				c, err = readConfig(*file)
				if err != nil {
					return err
				}
				break
			}
		}
	}
	var skippedDelegated int64
	livePick, liveBackup := ctx.Value(liveSelectionKey{}).(liveSelection)
	if liveBackup && livePick.Binding != binding(c) {
		return errPolicy
	}
	if cmd == "backup" && len(backupPaths) == 0 && pos == "" && (!filesOnly || all) && !binlogsOnly && livePick.Job == "" && livePick.Jobs == nil {
		m, policyErr := managed(*file, c)
		if policyErr != nil && !errors.Is(policyErr, os.ErrNotExist) && (!errors.Is(policyErr, errPolicy) || len(m.Active.Folders) > 0) {
			skippedDelegated = int64(max(1, len(m.Active.Folders)))
			journal.warn("Cannot confirm delegated folders. Review console approval after local changes. Only local sources will be backed up.")
		} else if policyErr == nil && len(m.Active.Folders) > 0 {
			extra, _, e := m.sources(*file, c, m.Active.Folders, m.IDs)
			if e == nil {
				c.Jobs = append(c.Jobs, extra...)
			} else {
				skippedDelegated = int64(len(m.Active.Folders))
				journal.warn("Unsafe managed source. Only local sources will be backed up.")
			}
		}
	}
	var selectedJobs []string
	if cmd == "backup" && len(backupPaths) > 0 {
		if offlineRecovery {
			return errors.New("offline recovery cannot back up paths")
		}
		selectedJobs, c, err = prepareBackupPaths(ctx, *file, c, backupPaths, pos, dry, workers, backupInclude, backupExclude, out, log)
		if err != nil {
			return err
		}
		if dry || configure {
			return nil
		}
		journal.info("Backing up %d selected source%s.", len(selectedJobs), pluralSuffix(int64(len(selectedJobs))))
	}
	if cmd == "backup" && len(backupPaths) == 0 && pos == "" && !filesOnly {
		all = true
	}
	if cmd == "backup" && all && pos != "" {
		return errors.New("choose one backup job or --all")
	}
	journal.protect(c)
	journal.debugf("Command %s; loaded configuration %q", cmd, *file)
	journal.debugf("Configuration ready: host=%q, jobs=%d", c.Host, len(c.Jobs))
	opt := c.options(*file)
	autoWorkers := c.Adaptive && os.Getenv("SOVREL_WORKERS") == ""
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "workers" || f.Name == "concurrent" {
			autoWorkers = false
		}
		if f.Name == "skip-locked-files" {
			opt.StrictLockedFiles = !skipLockedFiles
		}
	})
	opt.Info = func(message string) { journal.info("%s", message) }
	opt.Warning = func(message string) { journal.warn("%s", message) }
	if parallelCommand {
		if quietBackup(ctx, c, cmd, time.Now(), &opt) {
			workers = 1
			journal.info("Quiet backup active. Using one worker and pacing source chunks at 16 MiB/s.")
		} else if autoWorkers {
			s3Read := c.Repository.Bucket != "" && c.RateMiB == 0 && !*fromReplica && (cmd == "restore" || cmd == "verify" && full && !repair && !repairPreview)
			workers = adaptiveOperationWorkers(ctx, c, parallel.MaxWorkers, s3Read)
		}
		opt.Workers = workers
		journal.debugf("Using %d repository workers", workers)
	}
	if journal.debug {
		opt.Debug = func(message string) { journal.debugf("%s", message) }
	}
	var jobs []model.Job
	if cmd == "backup" {
		selected := make(map[string]bool)
		for _, name := range selectedJobs {
			selected[name] = true
		}
		for _, j := range c.Jobs {
			if (livePick.Jobs != nil && !livePick.Jobs[j.Name]) || livePick.Job != "" && j.Name != livePick.Job {
				continue
			}
			if binlogsOnly && (j.Database == nil || j.Database.PITRBase == "") {
				continue
			}
			if (all && (!filesOnly || j.Database == nil && j.Capture == nil)) || j.Name == pos || selected[j.Name] {
				if filesOnly && (j.Database != nil || j.Capture != nil) {
					continue
				}
				jobs = append(jobs, j)
			}
		}
		if livePick.Jobs != nil && len(jobs) != len(livePick.Jobs) {
			return errPolicy
		}
		if len(jobs) == 0 {
			if binlogsOnly {
				return errors.New("no binlog archive configured; use database add with --pitr-base and --binlog-dir on a dedicated server")
			}
			return fmt.Errorf("no configured job matches %q", pos)
		}
		if resumeSQL && !stagesSQL(jobs[0]) {
			return errors.New("--resume-sql requires a locked or best-effort SQL backup")
		}
	}
	if cmd == "restore" {
		var finish func(bool)
		ctx, finish = maint.WithRestoreWriteback(ctx)
		defer func() { finish(err == nil) }()
	}
	var manual *cliObserver
	if !offlineRecovery && !*readOnly {
		task := cmd
		if task == "backup" && dry {
			task = "dry-run"
		}
		if task == "prune" && !apply {
			task = "preview"
		}
		ctx, manual = startCLIReport(ctx, baseConfig, *file, c, task, jobs, journal)
		if manual != nil {
			defer func() { manual.finish(err) }()
			if cmd == "restore" {
				ctx = maint.WithRestoreSource(ctx, manual.restoreSource)
			}
		}
	}
	if cmd == "backup" && dry {
		for _, j := range jobs {
			reportOperation(ctx, OperationProgress{Phase: PhasePrepare, Job: j.Name})
			if j.Capture != nil {
				fmt.Fprintf(out, "capture %s: %s\n", j.Name, j.Capture.Kind)
				continue
			}
			if j.Database != nil {
				fmt.Fprintf(out, "database %s: %s %s\n", j.Name, j.Database.Engine, databaseSourceName(j.Database))
				continue
			}
			if estimate {
				files, size, omitted, e := engine.EstimateSelection(ctx, opt, j)
				if e != nil {
					return e
				}
				if _, e = fmt.Fprintf(out, "%s files=%d logical_bytes=%d omitted=%d\n", j.Name, files, size, omitted); e != nil {
					return e
				}
				continue
			}
			if err = engine.Preview(ctx, opt, j, out); err != nil {
				return err
			}
		}
		return nil
	}
	if disaster {
		return testRecoveryAccess(ctx, c, *identity, *fingerprint, *phraseFile, secondCopy, true, workers, journal)
	}
	if cmd == "backup" && !dry {
		journal.info("Checking repository access and backup lock...")
	}
	if cmd == "backup" || cmd == "verify" || cmd == "prune" || cmd == "restore" {
		if err := space.Check(c.CacheDir, 1<<20); err != nil {
			return fmt.Errorf("local cache: %w", err)
		}
	}
	reportOperation(ctx, OperationProgress{Phase: PhaseConnect})
	journal.debugf("Connecting to repository...")
	openStore := store.New
	if *readOnly {
		if c.Repository.LocalPath == "" {
			return errors.New("--read-only requires a disconnected local copy")
		}
		repo := filepath.Join(c.Repository.LocalPath, filepath.FromSlash(c.Repository.Prefix))
		if desktopPathInside(c.CacheDir, repo) || (cmd == "restore" && desktopPathInside(dest, repo)) {
			return errors.New("use a cache and a restore destination outside the repository")
		}
		openStore = store.OpenReadOnly
		journal.info("Offline recovery without a repository lock. Keep this copy disconnected from writers.")
	} else if *fromReplica {
		if c.Replica == nil {
			return errors.New("no second copy is configured")
		}
		if cmd == "restore" {
			for _, repo := range []store.Config{c.Repository, *c.Replica} {
				if repo.LocalPath != "" && desktopPathInside(dest, filepath.Join(repo.LocalPath, filepath.FromSlash(repo.Prefix))) {
					return errors.New("restore outside both repositories")
				}
			}
		}
		c.Repository = *c.Replica
		c.CacheDir = filepath.Join(c.CacheDir, "read-replica")
		openStore = store.OpenReadOnly
		journal.info("Reading the second copy in read-only mode.")
	} else if cmd != "init" && c.Repository.LocalPath != "" {
		openStore = store.OpenExisting
	}
	s, err := openStore(ctx, c.Repository)
	if err != nil {
		return identifyMissing(err, "destination")
	}
	closeRepository := func() {}
	if closer, ok := s.(io.Closer); ok {
		closeRepository = func() { _ = closer.Close() }
	}
	defer func() { closeRepository() }()
	if cmd == "backup" {
		if err := checkDestinationSpace(ctx, s); err != nil {
			return err
		}
	}
	var replica *store.Replica
	if c.Replica != nil && (cmd == "init" || cmd == "backup" || (cmd == "prune" && apply)) {
		var closeReplica func()
		replica, closeReplica, err = openReplica(ctx, s, c.Replica)
		if err != nil {
			return err
		}
		defer closeReplica()
		s = replica
	}
	var v *vault.Vault
	if cmd == "init" {
		if c.PublicKey == "" || c.SecretFile == "" || c.LocalVault == "" {
			return errors.New("init requires recovery_public_key, local_vault and secret_file")
		}
		journal.info("Initializing repository...")
		v, err = vault.InitWithCipher(ctx, s, c.LocalVault, c.SecretFile, c.PublicKey, c.SecretMode == "phrase", c.Encryption)
		if err != nil {
			return err
		}
		if c.SecretMode == "phrase" {
			fmt.Fprintf(out, "repository fingerprint: %s\nThe phrase can recover this repository remotely. Keep the offline kit as an additional method.\n", v.Fingerprint())
		} else {
			fmt.Fprintf(out, "repository fingerprint: %s\nKeep this fingerprint with the offline private identity.\n", v.Fingerprint())
		}
		journal.success("Repository initialized.")
		return nil
	}
	journal.debugf("Opening local vault...")
	if *identity != "" {
		v, err = vault.Recover(ctx, s, *identity, *fingerprint)
	} else if *phraseFile != "" {
		v, err = vault.RecoverWithPhraseFile(ctx, s, *phraseFile)
	} else {
		v, err = vault.Load(c.LocalVault, c.SecretFile)
		err = identifyMissing(err, "vault")
	}
	if err != nil {
		return err
	}
	configuredCipher, _ := vault.NormalizeEncryption(c.Encryption) // validated by readConfig
	// An offline recovery kit authenticates the cipher in the original repository.
	// A minimal recovery config may omit it, while an explicit value still pins it.
	if configuredCipher != v.Encryption() && (!offlineRecovery || !c.encryptionDefaulted) {
		return fmt.Errorf("configuration encryption=%s differs from initialized repository encryption=%s; use a new empty repository prefix to choose another mode", c.Encryption, v.Encryption())
	}
	if err = vault.Validate(ctx, s, v); err != nil {
		return identifyMissing(err, "header")
	}
	if replica != nil {
		if err = replica.Ready(ctx); err != nil {
			return err
		}
	}
	journal.debugf("Repository identity verified.")
	if cmd == "unlock" {
		return unlock(ctx, s, v, token)
	}
	// Status only samples immutable headers and retries a disappearing commit.
	// Readers that need referenced pages or packs still exclude concurrent prune.
	var lock *repositoryLock
	release := func() error { return nil }
	if cmd != "status" && !*fromReplica && !*readOnly {
		journal.debugf("Acquiring repository lock...")
		lock, err = acquireWithRecovery(ctx, s, v, c.Host, cmd, c.Repository, c.CacheDir)
		if err != nil {
			return err
		}
		release = func() error { return lock.releaseFinished(c.CacheDir) }
	}
	if cmd == "backup" && c.SecretMode == "phrase" && !offlineRecovery {
		if e := vault.EnsurePhraseRecovery(ctx, s, c.LocalVault, c.SecretFile); e != nil {
			journal.warn("Could not enable recovery by phrase: %v. This backup will continue; keep the recovery kit safe.", e)
		}
	}
	if (cmd == "backup" || cmd == "restore") && (c.Repository.LocalPath == "" || replica != nil || c.RateMiB > 0) {
		transfers := newTransferStore(s, c, lock, v, journal)
		if cmd == "backup" && c.Repository.Bucket != "" {
			for _, j := range jobs {
				if c.Adaptive || j.Database != nil {
					transfers.window = newS3Window(workers)
					break
				}
			}
		}
		if c.Repository.Bucket != "" && (transfers.window == nil || cmd == "restore") {
			transfers.window = newS3FixedCeiling(workers)
		}
		defer transfers.close()
		s = transfers
	}
	started := time.Now()
	capture, _ := ctx.Value(captureKey{}).(*time.Time)
	if capture == nil {
		capture = new(time.Time)
		ctx = context.WithValue(ctx, captureKey{}, capture)
	}
	recordCompleteBackup := cmd == "backup" && all && !binlogsOnly && len(jobs) == len(c.Jobs) && !offlineRecovery && !isScheduledTask(ctx)
	defer func() {
		if !offlineRecovery && (cmd == "backup" || cmd == "verify" || cmd == "restore" || cmd == "prune" && apply) {
			action := cmd
			if reconcile {
				action = "reconcile-preview"
				if acceptance != "" {
					action = "accept-loss"
				}
			}
			if repairPreview {
				action = "repair-preview"
			} else if repair {
				action = "repair"
			}
			if auditErr := recordAudit(c, v, action, started, isScheduledTask(ctx), err); auditErr != nil {
				journal.warn("Could not update local audit log. Run sovrel audit to check it. %v", auditErr)
			}
		}
		if cmd == "backup" && err != nil && !errors.Is(err, context.Canceled) {
			var partial PartialBackupError
			if !errors.As(err, &partial) {
				if logErr := updateDay(c, func(day *DaySummary) { day.Failed++ }); logErr != nil {
					journal.warn("Could not save failure to protection history: %v", logErr)
				}
			}
		}
		if e := release(); e != nil {
			if lock != nil && store.Transient(e) && !errors.Is(e, store.ErrConflict) {
				e = errors.Join(e, rememberRelease(c.CacheDir, v, lock.busy))
			}
			err = errors.Join(err, fmt.Errorf("release repository lock: %w", e))
		} else if lock != nil {
			journal.debugf("Repository lock released.")
		}
		if recordCompleteBackup {
			var e error
			if partial, ok := err.(PartialBackupError); ok {
				e = saveManualPartial(c.CacheDir, time.Now(), partial)
			} else if err == nil {
				e = saveManualCapture(c.CacheDir, time.Now(), *capture)
			}
			if e != nil {
				journal.warn("Could not save manual backup status: %v", e)
			}
		}
	}()
	cache := filepath.Join(c.CacheDir, v.Fingerprint())
	if err = os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	opt.CacheDir = cache
	verifyRepository := func(repo store.Store, label string) error {
		progress := fileProgressLog(ctx, journal, PhaseVerify, label, "packs")
		// Respect the locally approved console schedule. Applied cleanups also
		// check packs and can be the only scheduled visits to this repository.
		interval := cadence(effectiveSchedule(*file, c).VerifyInterval)
		if prune := cadence(c.PruneInterval); !c.CleanupPaused && prune > 0 && (interval == 0 || prune < interval) {
			interval = prune
		}
		if reconcile {
			plan, e := maint.Reconcile(ctx, repo, v, cache, c.VerifyDays, workers, acceptance, progress, func(r maint.RestoreTestResult) {
				if !r.Skipped {
					journal.info("Restore sample passed for %q (%d bytes).", r.Job, r.Bytes)
				}
			})
			if e != nil {
				return e
			}
			if acceptance == "" {
				for _, id := range plan.Missing {
					fmt.Fprintln(out, "missing", id)
				}
				fmt.Fprintf(out, "WARNING: %d lost points, %d surviving. Recover from replicas first. Only if loss is permanent, run verify --reconcile --accept-loss %s. This acknowledges loss and allows retention again.\n", len(plan.Missing), len(plan.Surviving), plan.Token)
			} else {
				journal.success("Lost history acknowledged after full verification and restore sampling. Receipt %s.", plan.Token)
			}
			return nil
		}
		if !isScheduledTask(ctx) && !restoreTest && !full {
			return maint.VerifyAtInterval(ctx, repo, v, cache, c.VerifyDays, interval, full, progress, nil, workers)
		}
		return maint.VerifyAtInterval(ctx, repo, v, cache, c.VerifyDays, interval, full, progress, func(result maint.RestoreTestResult) {
			if result.Skipped {
				observation(ctx, result.Job, "empty", 0, false)
				journal.info("Restore test skipped for %q. No nonempty files.", result.Job)
				return
			}
			kind := "complete file"
			if result.Partial {
				kind = "sampled chunk"
			}
			if !offlineRecovery {
				recordDrill(c, result.Snapshot, result.Job, kind, result.Duration)
				observation(ctx, result.Job, checkKind(kind), result.Bytes, false)
			}
			journal.success("Restore test passed for %q (%s, %d bytes, snapshot %s).", result.Job, kind, result.Bytes, result.Snapshot)
		}, workers)
	}
	if cmd == "verify" {
		reportOperation(ctx, OperationProgress{Phase: PhaseVerify})
		if isScheduledTask(ctx) {
			drill = c.RestoreDrill == "full"
			sqlDrill = c.RestoreDrill == "sql"
		}
		if repair || repairPreview {
			count, e := recoverObjects(ctx, c, s, v, cache, workers, repair, lock, journal)
			if e != nil {
				return e
			}
			if repairPreview {
				_, e = fmt.Fprintf(out, "repairable_objects=%d\n", count)
				return e
			}
			full = true
		}
		verifyErr := verifyRepository(s, "Verify")
		if reconcile {
			return verifyErr
		}
		if verifyErr != nil && !repair && !offlineRecovery && isScheduledTask(ctx) && c.AutoRepair && ctx.Err() == nil && !store.Operational(verifyErr) {
			journal.warn("Verification failed: %v. Checking the second copy.", verifyErr)
			repair = true
			count, e := recoverObjects(ctx, c, s, v, cache, workers, true, lock, journal)
			if e != nil || count == 0 {
				return errors.Join(verifyErr, e)
			}
			full = true
			verifyErr = verifyRepository(s, "Verify")
		}
		if verifyErr != nil {
			return verifyErr
		}
		if isScheduledTask(ctx) && c.CheckRecoveryPhrase && !offlineRecovery {
			if e := testRecoveryAccess(ctx, c, "", "", "", false, false, workers, journal); e != nil {
				return e
			}
		}
		if !(drill || sqlDrill) {
			return nil
		}
		var importer maint.SQLDrill
		if sqlDrill {
			importer = importDrillSQL
		}
		journal.info("Starting isolated full restore drill...")
		return maint.RestoreDrill(drillProgress(ctx), s, v, cache, c.Host, c.Jobs, workers, importer, func(job, id string, elapsed time.Duration) {
			if !offlineRecovery {
				kind := "Full restore"
				if sqlDrill && isSQLJob(c, job) {
					kind = "Full restore + SQL drill"
				}
				recordDrill(c, id, job, kind, elapsed)
				observation(ctx, job, checkKind(kind), 0, false)
			}
			journal.success("Restore drill passed for %q in %s (snapshot %s).", job, elapsed.Round(time.Millisecond), id)
		})
	}
	if cmd == "restore" {
		var selectedPaths []string
		if pathsJSON != "" {
			if selection != "" || latest || restoreJob != "" || pos == "latest" {
				return errors.New("--paths-json requires an explicit snapshot and cannot be combined with --path, --job or --latest")
			}
			if err := json.Unmarshal([]byte(pathsJSON), &selectedPaths); err != nil || len(selectedPaths) == 0 {
				return errors.New("--paths-json needs a nonempty JSON array of archive paths")
			}
		} else {
			selection, restoreJob, err = resolveRestorePath(c, selection, restoreJob)
			if err != nil {
				return err
			}
		}
		markerSelection := selection
		if filtering {
			var preview func(int, int64)
			if previewRestore {
				preview = func(entries int, bytes int64) {
					journal.info("Restore preview: %d entries, %d regular file bytes. No files written.", entries, bytes)
				}
			}
			ctx, markerSelection, err = maint.WithRestorePatterns(ctx, includeGlob, excludeGlob, preview)
			if err != nil {
				return err
			}
		}
		if latest && !previewRestore {
			pending, e := maint.PendingRestore(dest, v, markerSelection)
			if e != nil {
				return e
			}
			if pending != "" {
				pos, latest = pending, false
				journal.info("Continuing interrupted restore of snapshot %s.", pos)
			}
		}
		if latest {
			var chosen model.Snapshot
			chosen, err = findLatestSnapshot(ctx, s, v, c.Host, offlineRecovery, restoreJob, selection, workers)
			if err != nil {
				return err
			}
			pos = chosen.ID
			journal.info("Restoring %s backup from %s (snapshot %s).", chosen.Job, chosen.Created.Local().Format("2006-01-02 15:04:05 MST"), pos)
		} else if restoreJob != "" {
			chosen, e := engine.ReadSnapshotHeader(ctx, s, v, pos)
			if e != nil {
				return e
			}
			if chosen.Job != restoreJob {
				return fmt.Errorf("snapshot %s belongs to backup %s, not %s", pos, chosen.Job, restoreJob)
			}
		}
		ctx = maint.WithRestoreWarning(ctx, func(n int64) { journal.warn("Snapshot %s is partial. Omitted source entries: %d.", pos, n) })
		if restoreMetadata {
			ctx = maint.WithExtendedMetadata(ctx)
		}
		if journal.debug && saveAs == "" {
			ctx = maint.WithRestoreMetrics(ctx, func(m maint.RestoreMetrics) {
				journal.debugf("Restore timing: manifest=%s catalog=%s preparation=%s first_published=%s last_published=%s total=%s", m.Manifest, m.Catalog, m.Preparation, m.FirstPublished, m.LastPublished, m.Total)
				journal.debugf("Restore work (overlapping): verified_reads=%s fetches=%d repeated_first_65536=%d grouped_stage=%s grouped_sync=%s batches=%d directories=%d grouped_files=%d ordinary_files=%d", m.FetchAndVerify, m.Fetches, m.Repeated, m.Stage, m.Sync, m.Batches, m.Directories, m.Grouped, m.Ordinary)
			})
		}
		if previewRestore {
			journal.info("Checking the restore selection...")
		} else {
			journal.info("Restoring into %s...", dest)
		}
		reportOperation(ctx, OperationProgress{Phase: PhaseRestore})
		start := time.Now()
		observe := observeRestore(ctx, journal)
		var bytesDone int64
		report := func(p maint.RestoreProgress) { observe(p); bytesDone = max(bytesDone, p.BytesDone) }
		if saveAs != "" {
			name, e := maint.RestoreSingleFile(ctx, s, v, pos, selection, saveAs, cache, keepBoth, report, workers)
			if e == nil {
				journal.success("Saved recovered file to %q.", name)
			}
			return e
		}
		if !filtering && !offlineRecovery && !*fromReplica {
			plan := RestoreTicket{Snapshot: pos, Destination: dest, Path: selection, Paths: selectedPaths}
			if e := saveTicket(c, v, plan); e != nil {
				journal.warn("Could not save restore shortcut: %v", e)
			}
			defer func() {
				if err == nil {
					finishTicket(c, v, bytesDone, time.Since(start))
				}
			}()
		}
		if len(selectedPaths) > 0 {
			return maint.RestorePathsWithProgress(ctx, s, v, pos, selectedPaths, dest, cache, report, workers)
		}
		return maint.RestoreWithProgress(ctx, s, v, pos, selection, dest, cache, report, workers)
	}
	if cmd == "status" {
		return maint.Status(ctx, s, v, cache, out, workers)
	}
	if browse {
		dir, job, e := resolveRestorePath(c, selection, restoreJob)
		if e != nil {
			return e
		}
		if pos == "" || pos == "latest" {
			chosen, e := findLatestSnapshot(ctx, s, v, c.Host, offlineRecovery, job, dir, workers)
			if e != nil {
				return e
			}
			pos = chosen.ID
		}
		listing := archiveListing{dir: dir, recursive: recursive}
		snap, e := engine.VisitRestoreEntries(ctx, s, v, pos, workers, listing.page)
		if e != nil {
			return e
		}
		if job != "" && snap.Job != job {
			return fmt.Errorf("snapshot %s belongs to backup %q, not %q", pos, snap.Job, job)
		}
		if e = release(); e != nil {
			return e
		}
		release = func() error { return nil }
		return listing.print(out, snap)
	}
	if cmd == "snapshots" {
		snaps, e := engine.ListSnapshots(ctx, s, v, workers)
		if e != nil {
			return e
		}
		sort.Slice(snaps, func(i, j int) bool { return snaps[i].Created.After(snaps[j].Created) })
		// Printing to a closed pipe can terminate the CLI before deferred cleanup.
		// The snapshot list is already in memory, so release the repository lock
		// before writing it to stdout.
		if e := release(); e != nil {
			return e
		}
		release = func() error { return nil }

		for _, snap := range snaps {
			if snap.OmittedEntries() > 0 {
				journal.warn("Snapshot %s is partial. Omitted source entries: %d.", snap.ID, snap.OmittedEntries())
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", snap.ID, snap.Created.UTC().Format(time.RFC3339), snap.Host, snap.Job)
		}
		return nil
	}
	if cmd == "prune" {
		reportOperation(ctx, OperationProgress{Phase: PhaseRetention})
		current, err := readLockedRetention(*file, c)
		if err != nil {
			return err
		}
		if current.CleanupPaused {
			if apply {
				return errors.New("Cleanup paused by emergency hold. Use retention resume after review.")
			}
			fmt.Fprintln(out, "Cleanup paused by emergency hold. Preview only.")
		}
		retention := current.retentionPolicy()
		if apply {
			verified := store.NewMetadataCache(s, 64<<20)
			reportOperation(ctx, OperationProgress{Phase: PhaseVerify})
			if err = verifyRepository(verified, ""); err != nil {
				return err
			}
			current, err = readLockedRetention(*file, current)
			if err != nil {
				return err
			}
			if current.CleanupPaused {
				return errors.New("Cleanup paused by emergency hold")
			}
			retention = current.retentionPolicy()
			reportOperation(ctx, OperationProgress{Phase: PhaseCleanup})
			return maint.PruneWithPolicy(ctx, verified, v, c.Host, retention, true, out, workers)
		}
		return maint.PruneWithPolicy(ctx, s, v, c.Host, retention, false, out, workers)
	}
	var failures []error
	targets := map[string]bool{}
	partial := PartialBackupError{SkippedSourceEntries: skippedDelegated}
	if skippedDelegated > 0 {
		observation(ctx, "", "skipped", skippedDelegated, false)
	}
	observer, _ := ctx.Value(progressObserverKey{}).(func(OperationProgress))
	future := futureJobBytes(cache, jobs, opt)
	var completedBytes int64
	for jobIndex, j := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		jobStarted := time.Now()
		var count, total int64
		var cachedEstimate, rebuild bool
		var inventory fileInventory
		reportOperation(ctx, OperationProgress{Phase: PhasePrepare, Job: j.Name, consoleTotal: len(jobs)})
		if j.Capture != nil {
			journal.info("Preparing %s for %s...", j.Capture.Kind, j.Name)
			if j.Capture.Kind == "inventory" {
				schedule, err := yaml.Marshal(portableSchedule(c))
				if err != nil {
					return err
				}
				opt.InventorySchedule = schedule
			}
		} else if j.Database != nil {
			journal.info("Preparing database backup %s...", j.Name)
			previous := readEstimate(cache, j.Name)
			if previous.Bytes > 0 {
				total = previous.Bytes
				cachedEstimate = true
				if previous.Duration > 0 {
					journal.info("Previous SQL backup for %s: %s in %s. Using this size as an estimate.", j.Name, readableBytes(total), previous.Duration.Round(time.Millisecond))
				}
			}
		} else {
			inventory = newFileInventory(cache, j, opt, journal)
			previous := inventory.prepare(ctx, opt, j, estimate)
			count, total = previous.Files, previous.Bytes
			cachedEstimate = count > 0 || total > 0
			rebuild = !estimate && total == 0 && (count >= largeInventory || previous.Pending || manual.interruptedInventory(j.Name))
		}
		journal.info("Preparing cache and backing up %s...", j.Name)
		var snap model.Snapshot
		var stats model.Stats
		var e error
		progress := newBackupProgress(log, j.Name, count, total)
		progress.approx = cachedEstimate
		progress.single = len(jobs) == 1 && j.Database == nil && j.Capture == nil
		if future != nil {
			progress.overall = true
			progress.before, progress.after = completedBytes, future[jobIndex]
		}
		progress.feed = journal.feed
		if c.Repository.Bucket != "" && c.Replica == nil {
			progress.sink = "S3"
		} else {
			progress.sink = "upload"
		}
		progress.redact = journal.redact
		progress.logLine = func(format string, args ...any) {
			journal.writeLocked("INFO", cyan, format, args...)
		}
		journal.progress = progress
		emitBackup := func(stats model.Stats) {
			journal.mu.Lock()
			size, files := progress.bytes, progress.files
			var forecast *fleet.Forecast
			var fileSeconds int64
			if j.Database == nil && j.Capture == nil {
				now := time.Now()
				projection := progress.project(stats, now)
				fileSeconds = progress.fileETA(stats, now)
				forecast = &projection
			}
			journal.mu.Unlock()
			var indexMS int64
			backoff := false
			if tr, ok := s.(*transferStore); ok && tr.window != nil {
				tr.window.mu.Lock()
				backoff = time.Now().Before(tr.window.holdUntil)
				// Reuse the existing small index GET baseline. It includes remote
				// processing and is not a network ping. No extra storage requests.
				if tr.window.s3 {
					indexMS = min(int64(3600000), tr.window.indexes[0].baseline.Milliseconds())
				}
				tr.window.mu.Unlock()
			}
			observer(OperationProgress{forecast: forecast, estimatedFiles: files, fileSeconds: fileSeconds, networkBackoff: backoff, s3IndexMS: indexMS, Phase: PhaseBackup, Job: j.Name, Stats: stats, Done: stats.ProcessedBytes, Total: size, Estimated: size > 0})
		}
		lastSample := time.Now()
		// During a cold rebuild the agent may spend minutes loading indexes.
		// Use a separate unit and reset the rate clock before transferring.
		var lastCacheSample, lastCacheLog time.Time
		var lastCleanupLog time.Time
		opt.CacheCleanupProgress = func(done, total int) {
			if observer != nil {
				observer(OperationProgress{Phase: PhaseCache, Job: j.Name, Done: int64(done), Total: int64(total)})
			}
			if done == 0 || done == total || time.Since(lastCleanupLog) >= 10*time.Second {
				journal.info("Updating local deduplication cache for %s: %d/%d obsolete pack references removed (%.1f%%).", j.Name, done, total, 100*float64(done)/float64(total))
				lastCleanupLog = time.Now()
			}
		}
		opt.CacheProgress = func(done, indexes int) {
			now := time.Now()
			if done == indexes {
				if indexes > 0 {
					journal.info("Backup indexes synchronized for %s (%d/%d).", j.Name, done, indexes)
				}
				if j.Database == nil && j.Capture == nil {
					journal.info("Scanning files and backing up %s...", j.Name)
				}
				progress.start, lastSample = now, now
				if observer != nil {
					emitBackup(model.Stats{})
				}
				return
			}
			if now.Sub(lastCacheSample) < time.Second {
				return
			}
			lastCacheSample = now
			if observer != nil {
				observer(OperationProgress{Phase: PhaseCache, Job: j.Name, Done: int64(done), Total: int64(indexes)})
			}
			if now.Sub(lastCacheLog) >= 30*time.Second {
				if done == 0 && indexes > 0 {
					journal.info("Updating the shared deduplication cache. Counts refer to repository indexes, not source files. Verified batches are saved locally.")
				}
				lastCacheLog = now
				journal.info("Synchronizing backup indexes for %s (%d/%d).", j.Name, done, indexes)
			}
		}
		committing := false
		opt.BeforeCommit = func() {
			committing = true
			journal.info("Saving restore point for %s...", j.Name)
			reportOperation(ctx, OperationProgress{Phase: PhaseCommit, Job: j.Name})
		}
		// SQL capture and repository processing can report concurrently.
		// Never re-enter the observer or wait on it while holding the log lock.
		var samples sync.Mutex
		progress.notify = func(stats model.Stats) {
			if observer == nil || !samples.TryLock() {
				return
			}
			defer samples.Unlock()
			if !committing && time.Since(lastSample) >= 500*time.Millisecond {
				lastSample = time.Now()
				emitBackup(stats)
			}
		}
		var relay *cliSamples
		if manual != nil {
			relay = &cliSamples{emit: emitBackup}
			progress.notify = relay.update
			before := opt.BeforeCommit
			opt.BeforeCommit = func() {
				relay.stop()
				before()
			}
		}
		opt.Progress = func(stats model.Stats) {
			journal.mu.Lock()
			if progress.sql != nil {
				stats.SQLExportedBytes = progress.sql.bytes.Load()
			}
			if !committing && (j.Database == nil || stats.ProcessedBytes > 0 || progress.sql != nil) {
				progress.update(stats)
			}
			journal.mu.Unlock()
			progress.notify(stats)
		}
		if j.Database != nil {
			snap, stats, e = runSQLBackup(ctx, s, v, opt, j, resumeSQL, journal)
			if e == nil && j.Database.PITRBase == "" {
				recordCapture(ctx, snap.Created)
			}
		} else if j.Capture != nil {
			snap, stats, e = engine.Backup(ctx, s, v, opt, j)
		} else {
			stop := func() {}
			if rebuild {
				stop = inventory.rebuild(ctx, opt, j, progress)
			}
			fileOpt := opt
			fileOpt.BatchProgress = true
			// File progress and SourceScanned are serialized by the writer.
			// Avoid taking the journal, relay and observer locks per tiny file.
			// Keep the first sample, stalled pack reports and the final totals.
			var lastFile time.Time
			counted := rebuild || estimate
			fileOpt.Progress = func(st model.Stats) {
				if st.PackWait == 0 && time.Since(lastFile) < 100*time.Millisecond {
					return
				}
				lastFile = time.Now()
				if !counted && st.Files >= largeInventory && (!cachedEstimate || count > 0 && st.Files > count) {
					counted = true
					stop = inventory.count(ctx, opt, j, progress, false)
				}
				opt.Progress(st)
			}
			fileOpt.SourceScanned = func(st model.Stats) {
				counted = true
				stop()
				journal.mu.Lock()
				previous := progress.files
				changed := progress.finishWalk(st)
				journal.mu.Unlock()
				if changed {
					if previous > 0 && previous != st.Files {
						journal.info("Source scan complete for %s: %d files processed (previous estimate: %d).", j.Name, st.Files, previous)
					}
					// File progress is serialized. Give observers the corrected
					// total even when the last sample was less than 500 ms ago.
					lastSample = time.Time{}
				}
				opt.Progress(st)
				if st.SkippedSourceEntries == 0 && st.SkippedLockedFiles == 0 {
					inventory.save(progressEstimate{Files: st.Files, Bytes: st.ProcessedBytes})
				} else if inventory.previous().Pending {
					// A partial backup is not an interrupted walk. Avoid an
					// extra metadata pass on every run of a partial source.
					inventory.save(progressEstimate{})
				}
			}
			snap, stats, e = engine.Backup(ctx, s, v, fileOpt, j)
			stop()
		}
		if relay != nil {
			relay.stop()
		}
		journal.mu.Lock()
		progress.finish(e == nil, stats)
		journal.progress = nil
		journal.mu.Unlock()
		if errors.Is(e, engine.ErrCacheBusy) && jobIndex == 0 {
			return localBackupBusy{e}
		}
		if e != nil {
			future = nil
			observation(ctx, j.Name, faultCode(e), 0, true)
			msg := fmt.Errorf("%s: %w", j.Name, e)
			journal.warn("Backup %s stopped: %v", j.Name, e)
			failures = append(failures, msg)
			if store.Transient(e) || errors.Is(e, errTransferAborted) {
				break // The session could not be recovered safely.
			}
			continue
		}
		if future != nil {
			completedBytes += stats.ProcessedBytes
			if completedBytes < 0 {
				future = nil
			}
		}
		if livePick.Check {
			targets[snap.ID] = true
		}
		if livePick.Hold {
			if pinErr := protectPoint(c, snap.ID, time.Now()); pinErr != nil {
				observation(ctx, j.Name, "hold-failed", 0, false)
				failures = append(failures, pinErr)
			} else {
				observation(ctx, j.Name, "protected", 24, false)
			}
		}
		if e := recordBackup(c, snap, stats); e != nil {
			journal.warn("Could not save local protection history: %v", e)
		}
		if j.Database != nil || j.Capture != nil {
			if e := saveProgressEstimate(cache, j.Name, stats.Files, stats.ProcessedBytes, time.Since(jobStarted)); e != nil {
				journal.warn("Could not save progress estimate for %s: %v", j.Name, e)
			}
		}
		if j.Database != nil {
			if j.Database.PITRBase == "" {
				journal.info("SQL data for %s: %s processed, %s reused, %s new, %s saved by compression.", j.Name, readableBytes(stats.ProcessedBytes), readableBytes(stats.ReusedBytes), readableBytes(stats.NewBytes), readableBytes(stats.SavedBytes))
			}
			journal.info("Repository uploads for %s took %s (%s content, %s metadata, %s active rate).", j.Name, stats.UploadTime.Round(time.Millisecond), readableBytes(stats.UploadedBytes), readableBytes(stats.MetadataBytes), sqlRate(stats.UploadedBytes+stats.MetadataBytes, stats.UploadTime))
		}
		journal.info("Snapshot saved: %s (%d file%s, %s read, %s reused, %s uploaded, %s verified).", snap.ID, stats.Files, pluralSuffix(stats.Files), readableBytes(stats.ReadBytes), readableBytes(stats.ReusedBytes), readableBytes(stats.UploadedBytes), readableBytes(stats.VerifiedBytes))
		if snap.OmittedEntries() > 0 {
			partial.SkippedLockedFiles += snap.SkippedLockedFiles
			partial.SkippedSourceEntries += snap.SkippedSourceEntries
			partial.Transient += stats.TransientOmissions
			partial.Denied += stats.DeniedOmissions
			journal.warn("Snapshot %s is partial. Omitted source entries: %d.", snap.ID, snap.OmittedEntries())
		}
		snap.Entries, snap.Pages, snap.Packs = nil, nil, nil
		reportOperation(ctx, OperationProgress{Phase: PhaseSaved, Job: j.Name, Stats: stats, Snapshot: snap, sourceKind: consoleKind(j)})
		if e = json.NewEncoder(out).Encode(struct {
			Job, Snapshot string
			Stats         model.Stats
		}{j.Name, snap.ID, stats}); e != nil {
			return e
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	if partial.OmittedEntries() > 0 {
		return partial
	}
	if livePick.Check {
		return checkNewPoints(ctx, c, targets, func(report func(maint.RestoreTestResult)) error {
			return maint.CheckSnapshots(ctx, s, v, cache, c.VerifyDays, targets, report, workers)
		})
	}
	journal.success("Backup completed successfully. Run verify and prune separately.")
	return nil
}
