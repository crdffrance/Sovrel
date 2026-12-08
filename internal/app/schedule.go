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

func maintenanceScheduleLabel(value string) string {
	if value == "" {
		return "off"
	}
	return value
}

func runDaemonSchedule(configPath string, args []string, out, log io.Writer) error {
	flags := flag.NewFlagSet("agent schedule", flag.ContinueOnError)
	flags.SetOutput(log)
	backup := flags.String("backup", "", "backup cadence: daily, off, 6h, 24h or 7d")
	verify := flags.String("verify", "", "verification cadence: off, 24h or 7d")
	prune := flags.String("prune", "", "retention cadence: off, 24h or 7d")
	clock := flags.String("time", "", "local HH:MM for daily backups")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("agent schedule accepts only --backup, --verify, --prune and --time")
	}
	if *backup == "" && *verify == "" && *prune == "" && *clock == "" {
		return errors.New("set at least one schedule option")
	}
	if err := validateBackupInterval(*backup); err != nil {
		return err
	}
	if *verify != "" {
		if _, err := parseScheduleInterval(*verify); err != nil {
			return fmt.Errorf("--verify: %w", err)
		}
	}
	if *prune != "" {
		if _, err := parseScheduleInterval(*prune); err != nil {
			return fmt.Errorf("--prune: %w", err)
		}
	}
	if *clock != "" {
		if len(*clock) != 5 {
			return errors.New("--time must be HH:MM")
		}
		if _, err := time.Parse("15:04", *clock); err != nil {
			return errors.New("--time must be HH:MM")
		}
	}
	current, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if *backup != "" {
		current.BackupInterval = *backup
	}
	if *verify != "" {
		current.VerifyInterval = *verify
	}
	if *prune != "" {
		current.PruneInterval = *prune
	}
	if backupScheduleLabel(current) == "off" && maintenanceScheduleLabel(current.VerifyInterval) == "off" && maintenanceScheduleLabel(current.PruneInterval) == "off" {
		return errors.New("all agent tasks would be disabled; use agent disable to stop the service")
	}
	if err := editConfigYAML(configPath, func(root *yaml.Node) error {
		for _, setting := range []struct{ name, value string }{
			{"backup_interval", *backup},
			{"verify_interval", *verify},
			{"prune_interval", *prune},
			{"backup_time", *clock},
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
	fmt.Fprintf(out, "backup=%s verify=%s prune=%s daily_time=%s\n", backupScheduleLabel(c), maintenanceScheduleLabel(c.VerifyInterval), maintenanceScheduleLabel(c.PruneInterval), c.BackupTime)
	return nil
}
