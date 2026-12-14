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

func maintenanceScheduleLabel(value string) string {
	if value == "" {
		return "off"
	}
	return value
}

// AgentSchedule contains schedule changes. Empty fields leave the setting as-is.
type AgentSchedule struct {
	Backup, Verify, Prune, DailyTime, ProtectionMaxAge string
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
	backup := flags.String("backup", "", "backup cadence: daily, off, 6h, 24h or 7d")
	verify := flags.String("verify", "", "verification cadence: off, 24h or 7d")
	prune := flags.String("prune", "", "retention cadence: off, 24h or 7d")
	clock := flags.String("time", "", "local HH:MM for daily backups")
	age := flags.String("protection-max-age", "", "alert after this long without a complete point: auto, off or duration")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("agent schedule accepts only --backup, --verify, --prune, --time and --protection-max-age")
	}
	changes := AgentSchedule{Backup: *backup, Verify: *verify, Prune: *prune, DailyTime: *clock, ProtectionMaxAge: *age}
	if changes == (AgentSchedule{}) {
		return errors.New("set at least one schedule option")
	}
	if err := changes.Validate(); err != nil {
		return err
	}
	if _, err := readConfig(configPath); err != nil {
		return err
	}
	if err := editConfigYAML(configPath, func(root *yaml.Node) error {
		for _, setting := range []struct{ name, value string }{
			{"backup_interval", *backup},
			{"verify_interval", *verify},
			{"prune_interval", *prune},
			{"backup_time", *clock},
			{"protection_max_age", *age},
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
	return nil
}
