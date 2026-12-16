package app

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const maxScheduleInterval = 365 * 24 * time.Hour

func parseScheduleInterval(value string) (time.Duration, error) {
	if value == "" || value == "off" {
		return 0, nil
	}
	var interval time.Duration
	if strings.HasSuffix(value, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(value, "d"))
		if err != nil || days < 1 || days > 365 {
			return 0, errors.New("use off or an interval from 1m to 365d (for example 6h or 7d)")
		}
		interval = time.Duration(days) * 24 * time.Hour
	} else {
		var err error
		interval, err = time.ParseDuration(value)
		if err != nil {
			return 0, errors.New("use off or an interval from 1m to 365d (for example 6h or 7d)")
		}
	}
	if interval < time.Minute || interval > maxScheduleInterval {
		return 0, errors.New("interval must be between 1m and 365d")
	}
	return interval, nil
}

func validateBackupInterval(value string) error {
	if value == "" || value == "daily" || value == "off" {
		return nil
	}
	if _, err := parseScheduleInterval(value); err != nil {
		return fmt.Errorf("backup_interval: %w", err)
	}
	return nil
}

func backupScheduleLabel(c Config) string {
	if c.BackupInterval == "" {
		return "daily"
	}
	return c.BackupInterval
}

func ProtectionAgeLimit(backupInterval, configured string) time.Duration {
	if configured == "off" {
		return 0
	}
	if configured != "" && configured != "auto" {
		interval, _ := parseScheduleInterval(configured)
		return interval
	}
	if backupInterval == "daily" || backupInterval == "" {
		return 48 * time.Hour
	}
	interval, _ := parseScheduleInterval(backupInterval)
	return 2 * interval
}

func ProtectionOverdue(now time.Time, interval, configured string, complete, enabled time.Time) bool {

	if complete.IsZero() {
		complete = enabled
	}
	limit := ProtectionAgeLimit(interval, configured)
	return limit > 0 && !complete.IsZero() && now.Sub(complete) > limit
}

func maintenanceScheduleLabel(value string) string {
	if value == "" {
		return "off"
	}
	return value
}

// AgentSchedule contains schedule changes. Empty fields leave the setting as-is.
type AgentSchedule struct {
	Backup, Verify, Prune, DailyTime, ProtectionMaxAge, RestoreDrill, SourceSnapshots string
}

func (s AgentSchedule) Validate() error {
	if err := validateBackupInterval(s.Backup); err != nil {
		return err
	}
	for _, setting := range []struct{ label, value string }{{"verify", s.Verify}, {"prune", s.Prune}} {
		if _, err := parseScheduleInterval(setting.value); err != nil {
			return fmt.Errorf("%s: %w", setting.label, err)
		}
	}
	switch s.RestoreDrill {
	case "", "sample", "full", "sql":
	default:
		return errors.New("invalid restore drill mode")
	}
	switch s.SourceSnapshots {
	case "", "off", "vss", "vss-required", "auto", "required":
	default:
		return errors.New("invalid snapshot mode")
	}
	if s.ProtectionMaxAge != "" && s.ProtectionMaxAge != "auto" && s.ProtectionMaxAge != "off" {
		if _, err := parseScheduleInterval(s.ProtectionMaxAge); err != nil {
			return fmt.Errorf("protection age: %w", err)
		}
	}
	if s.DailyTime != "" {
		if _, err := time.Parse("15:04", s.DailyTime); len(s.DailyTime) != 5 || err != nil {
			return errors.New("daily time must be HH:MM")
		}
	}
	return nil
}

func runDaemonSchedule(configPath string, args []string, out, log io.Writer) error {
	flags := flag.NewFlagSet("agent schedule", flag.ContinueOnError)
	flags.SetOutput(log)
	pause := flags.Duration("pause", 0, "pause the agent for up to one year, or 0 to resume")
	reconnect := flags.Bool("on-reconnect", false, "back up when the local destination returns")
	changesWatch := flags.Bool("watch-changes", false, "watch folders between scheduled scans")
	quiet := flags.Bool("quiet", false, "pace scheduled backups during limit hours")
	var paths []string
	flags.Func("watch-path", "only trigger on this file or folder (repeat for multiple, empty to clear)", func(p string) error {
		if p != "" {
			paths = append(paths, p)
		}
		return nil
	})
	adaptive := flags.Bool("adaptive", false, "adapt workers to available resources")
	battery := flags.Bool("pause-on-battery", false, "pause automatic work while on battery")
	hours := flags.String("limit-hours", "", "local rate limit window HH:MM-HH:MM (blank for all day)")
	rate := flags.Int("limit-mib", 0, "combined transfer target in MiB/s (0 = unlimited)")
	backup := flags.String("backup", "", "backup cadence: daily, off, 6h, 24h or 7d")
	verify := flags.String("verify", "", "verification cadence: off, 24h or 7d")
	prune := flags.String("prune", "", "retention cadence: off, 24h or 7d")
	clock := flags.String("time", "", "local HH:MM for daily backups")
	drill := flags.String("restore-drill", "", "scheduled verification recovery exercise: sample, full, sql")
	freeze := flags.String("source-snapshots", "", "Windows: off, vss, vss-required")
	age := flags.String("protection-max-age", "", "alert after this long without a complete point: auto, off or duration")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("agent schedule accepts named options only, see agent schedule --help")
	}
	changes := AgentSchedule{RestoreDrill: *drill, SourceSnapshots: *freeze, Backup: *backup, Verify: *verify, Prune: *prune, DailyTime: *clock, ProtectionMaxAge: *age}
	if *pause < 0 || *pause > 365*24*time.Hour {
		return errors.New("use a pause from 0 to 8760h")
	}
	var until time.Time
	if *pause != 0 {
		until = time.Now().UTC().Add(*pause)
	}
	controls := map[string]struct {
		key string
		val any
	}{
		"watch-path":       {"watch_paths", paths},
		"quiet":            {"quiet_backup", *quiet},
		"pause-on-battery": {"pause_on_battery", *battery}, "limit-hours": {"transfer_hours", *hours},
		"pause": {"pause_until", until}, "on-reconnect": {"backup_on_reconnect", *reconnect}, "watch-changes": {"watch_changes", *changesWatch}, "adaptive": {"adaptive_workers", *adaptive}, "limit-mib": {"transfer_mib_per_second", *rate}}
	var fields []string
	flags.Visit(func(f *flag.Flag) {
		if _, ok := controls[f.Name]; ok {
			fields = append(fields, f.Name)
		}
	})
	if changes == (AgentSchedule{}) && len(fields) == 0 {
		return errors.New("set at least one schedule option")
	}
	if err := changes.Validate(); err != nil {
		return err
	}
	current, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if err := validateWatchPaths(current, paths); err != nil {
		return err
	}
	if err := editConfigYAML(configPath, func(root *yaml.Node) error {
		for _, key := range fields {
			field := controls[key]
			if err := setControl(root, field.key, field.val); err != nil {
				return err
			}
		}
		for _, setting := range []struct{ name, value string }{
			{"backup_interval", *backup},
			{"verify_interval", *verify},
			{"prune_interval", *prune},
			{"backup_time", *clock},
			{"protection_max_age", *age}, {"restore_drill", *drill}, {"source_snapshots", *freeze},
		} {
			if setting.value != "" {
				setConfigScalar(root, setting.name, setting.value)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "backup=%s verify=%s prune=%s daily_time=%s protection_max_age=%s\n", backupScheduleLabel(c), maintenanceScheduleLabel(c.VerifyInterval), maintenanceScheduleLabel(c.PruneInterval), c.BackupTime, c.ProtectionMaxAge)
	printControls(c, out)
	fmt.Fprintf(out, "restore_drill=%s source_snapshots=%s\n", c.RestoreDrill, c.SourceSnapshots)
	return nil
}
