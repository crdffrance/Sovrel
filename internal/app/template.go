package app

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// Explicit allowlist. Templates can never introduce sources, credentials,
// destinations, deletion policies or code into a privileged agent.
type scheduleTemplate struct {
	Format   string `yaml:"format"`
	Backup   string `yaml:"backup_interval"`
	At       string `yaml:"backup_time"`
	Verify   string `yaml:"verify_interval"`
	Adaptive bool   `yaml:"adaptive_workers"`
	Battery  bool   `yaml:"pause_on_battery"`
	Limit    int    `yaml:"transfer_mib_per_second"`
	Hours    string `yaml:"transfer_hours"`
}

func portableSchedule(c Config) scheduleTemplate {
	return scheduleTemplate{Format: "sovrel-schedule-1", Backup: backupScheduleLabel(c), At: c.BackupTime, Verify: maintenanceScheduleLabel(c.VerifyInterval), Adaptive: c.Adaptive, Battery: c.PauseOnBattery, Limit: c.RateMiB, Hours: c.RateHours}
}
func runTemplate(path string, args []string, out io.Writer) error {
	c, err := readConfig(path)
	if err != nil {
		return err
	}
	current := portableSchedule(c)
	if len(args) == 1 && args[0] == "export" {
		return yaml.NewEncoder(out).Encode(current)
	}
	apply := len(args) == 3 && args[2] == "--apply"
	if (len(args) != 2 && !apply) || args[0] != "import" {
		return errors.New("use template export or template import FILE [--apply]")
	}
	data, err := readDaemonStateFile(args[1])
	if err != nil {
		return err
	}
	return applyScheduleTemplate(path, current, data, apply, out)
}

func ExportSchedule(path string) (string, error) {
	var buf bytes.Buffer
	err := runTemplate(path, []string{"export"}, &buf)
	return buf.String(), err
}

// PreviewSchedule retains the exact validated proposal. Confirming it never
// reads a potentially changed clipboard or external file again.
func PreviewSchedule(path, text string) (string, func() error, error) {
	c, e := readConfig(path)
	if e != nil {
		return "", nil, e
	}
	current := portableSchedule(c)
	var preview bytes.Buffer
	if e = applyScheduleTemplate(path, current, []byte(text), false, &preview); e != nil {
		return "", nil, e
	}
	return preview.String(), func() error {
		latest, e := readConfig(path)
		if e != nil {
			return e
		}
		if portableSchedule(latest) != current {
			return errors.New("the plan changed. Preview the template again")
		}
		return applyScheduleTemplate(path, current, []byte(text), true, io.Discard)
	}, nil
}

func applyScheduleTemplate(path string, current scheduleTemplate, data []byte, apply bool, out io.Writer) error {
	if len(data) > 4096 {
		return errors.New("schedule template exceeds 4 KiB")
	}
	var next scheduleTemplate
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if decoder.Decode(&next) != nil || decoder.Decode(new(any)) != io.EOF || next.Format != current.Format || next.At == "" || next.Backup == "" || next.Verify == "" || next.Limit < 0 || next.Limit > 10000 {
		return errors.New("invalid or unsupported schedule template")
	}
	if err := (AgentSchedule{Backup: next.Backup, DailyTime: next.At, Verify: next.Verify}).Validate(); err != nil {
		return err
	}
	if _, err := parseRateHours(next.Hours); err != nil {
		return err
	}
	var doc yaml.Node
	if err := doc.Encode(next); err != nil {
		return err
	}
	if !apply {
		before, _ := yaml.Marshal(current)
		after, _ := yaml.Marshal(next)
		_, err := fmt.Fprintf(out, "Current automation\n%s\nProposed automation\n%s\nPreview only. Use --apply to replace these settings.\n", before, after)
		return err
	}
	if err := editConfigYAML(path, func(root *yaml.Node) error {
		for i := 0; i < len(doc.Content); i += 2 {
			key, val := doc.Content[i], doc.Content[i+1]
			if key.Value == "format" {
				continue
			}
			removeConfigField(root, key.Value)
			root.Content = append(root.Content, key, val)
		}
		return nil
	}); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, "Automation settings applied. Sources, repositories, credentials and retention unchanged.")
	return err
}
