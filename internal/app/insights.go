package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

type PlanControls struct {
	PauseUntil                          time.Time
	OnReconnect, WatchChanges, Adaptive bool
	RateMiB                             int
}
type DaySummary struct {
	Date                         string
	Points, Partial, Alerts      int
	Logical, Files, Verified     int64
	UploadTime                   time.Duration
	Uploaded, Reused, Compressed int64
}
type DrillResult struct {
	At                  time.Time
	Job, Snapshot, Kind string
	Duration            time.Duration
}
type Insights struct {
	Replica       string
	LockDays      int
	LockMode      string
	CleanupPaused bool
	Timing        TimingControls
	Pinned        []string
	Independent   time.Time
	Days          []DaySummary
	Tests         []DrillResult
	Alerts        map[string]string
	Controls      PlanControls
}

func readSummary(c Config, name string, target any) error {
	b, err := readDaemonStateFile(filepath.Join(c.CacheDir, name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, target)
}
func writeSummary(c Config, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return saveAgentRecord(c.CacheDir, filepath.Join(c.CacheDir, name+".json"), data)
}
func pendingAlerts(c Config) (map[string]string, error) {
	alerts := map[string]string{}
	err := readSummary(c, "change-alerts", &alerts)
	for _, id := range c.ReviewedChanges {
		delete(alerts, id)
	}
	if alerts == nil {
		alerts = map[string]string{}
	}
	return alerts, err
}
func pendingAlert(c Config) string {
	alerts, _ := pendingAlerts(c)
	if len(alerts) > 0 {
		return "Unusual changes · Cleanup paused"
	}
	return ""
}

// Repository operations hold the per-repository lease. This local display
// history never authorizes pruning, which reads authenticated manifests.
func recordBackup(c Config, s model.Snapshot, stats model.Stats) error {
	if s.ChangeAlert != "" {
		alerts, err := pendingAlerts(c)
		if err != nil {
			return err
		}
		alerts[s.ID] = s.ChangeAlert
		if err = writeSummary(c, "change-alerts", alerts); err != nil {
			return err
		}
	}
	var days []DaySummary
	if err := readSummary(c, "protection-days", &days); err != nil {
		return err
	}
	now := time.Now()
	days = slices.DeleteFunc(days, func(d DaySummary) bool { return d.Date < now.AddDate(0, 0, -89).Format(time.DateOnly) })
	key := now.Format(time.DateOnly)
	i := slices.IndexFunc(days, func(d DaySummary) bool { return d.Date == key })
	if i < 0 {
		i = len(days)
		days = append(days, DaySummary{Date: key})
	}
	d := &days[i]
	d.Points++
	d.Logical += stats.ProcessedBytes
	d.Files += stats.Files
	d.Verified += stats.VerifiedBytes
	d.UploadTime += stats.UploadTime
	if s.ChangeAlert != "" {
		d.Alerts++
	}
	if s.OmittedEntries() != 0 {
		d.Partial++
	}
	d.Uploaded += stats.UploadedBytes + stats.MetadataBytes
	d.Compressed += stats.SavedBytes
	d.Reused += stats.ReusedBytes
	return writeSummary(c, "protection-days", days)
}
func recordDrill(c Config, id, job, kind string, elapsed time.Duration) {
	var tests []DrillResult
	if readSummary(c, "restore-tests", &tests) != nil {
		return
	}
	tests = append([]DrillResult{{time.Now(), job, id, kind, elapsed}}, tests...)
	_ = writeSummary(c, "restore-tests", tests[:min(len(tests), 100)])
}
func ReadInsights(path string) (i Insights, err error) {
	c, err := readConfig(path)
	if err != nil {
		return i, err
	}
	if c.Replica != nil {
		i.Replica = planDestinationLabel(Config{Repository: *c.Replica})
		i.LockDays = c.Replica.ObjectLockDays
		i.LockMode = c.Replica.ObjectLockMode
	}
	i.CleanupPaused = c.CleanupPaused
	i.Pinned = c.PinnedSnapshots
	i.Timing = TimingControls{c.PauseOnBattery, c.RateHours}
	i.Controls = PlanControls{c.PauseUntil, c.OnReconnect, c.WatchChanges, c.Adaptive, c.RateMiB}
	i.Alerts, err = pendingAlerts(c)
	return i, errors.Join(err, readSummary(c, "independent-test", &i.Independent), readSummary(c, "protection-days", &i.Days), readSummary(c, "restore-tests", &i.Tests))
}
func setControl(root *yaml.Node, key string, val any) error {
	removeConfigField(root, key)
	if val == false || val == 0 || val == (time.Time{}) {
		return nil
	}
	var node yaml.Node
	if err := node.Encode(val); err != nil {
		return err
	}
	root.Content = append(root.Content, yamlScalar(key), &node)
	return nil
}

func SetPlanControls(path string, options PlanControls) error {
	return SaveAutomation(path, options, nil)
}
func SaveAutomation(path string, options PlanControls, timing *TimingControls) error {
	if timing != nil {
		if _, err := parseRateHours(timing.RateHours); err != nil {
			return err
		}
	}
	return editConfigYAML(path, func(root *yaml.Node) error {
		if timing != nil {
			if err := setControl(root, "pause_on_battery", timing.PauseOnBattery); err != nil {
				return err
			}
			removeConfigField(root, "transfer_hours")
			if timing.RateHours != "" {
				setConfigScalar(root, "transfer_hours", timing.RateHours)
			}
		}
		for _, field := range []struct {
			key string
			val any
		}{
			{"pause_until", options.PauseUntil.UTC()},
			{"backup_on_reconnect", options.OnReconnect},
			{"watch_changes", options.WatchChanges},
			{"adaptive_workers", options.Adaptive},
			{"transfer_mib_per_second", options.RateMiB},
		} {
			if err := setControl(root, field.key, field.val); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestIndependentRestore(ctx context.Context, path, phrase, kit string) (err error) {
	c, err := readConfig(path)
	if err != nil {
		return err
	}
	if (phrase == "") == (kit == "") {
		return errors.New("choose one recovery method")
	}
	s, closeStore, err := openDesktopStore(ctx, c.Repository, true)
	if err != nil {
		return err
	}
	defer closeStore()
	v, err := (DesktopSetup{Phrase: phrase, RecoveryKit: kit}).recoverVault(ctx, s)
	if err != nil {
		return err
	}
	if err = vault.Validate(ctx, s, v); err != nil {
		return err
	}
	temp, err := os.MkdirTemp("", "sovrel-recovery-test-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(temp)) }()
	if err = privatefile.Restrict(temp, 0700); err != nil {
		return err
	}
	err = maint.RestoreDrill(ctx, s, v, temp, c.Host, c.Jobs, 2, nil, nil)
	if err != nil {
		return fmt.Errorf("independent restore: %w", err)
	}
	return writeSummary(c, "independent-test", time.Now())
}
