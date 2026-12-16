package main

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

const scheduleInputDelay = 350 * time.Millisecond

// Only display labels are localized. Preserve custom intervals and keep
// the daily wall clock distinct from an elapsed 24-hour interval.
var schedulePresets = []struct{ value, label, duration string }{
	{"daily", "Daily", ""},
	{"6h", "Every 6 hours", ""},
	{"12h", "Every 12 hours", ""},
	{"24h", "Every 24 hours", "24 hours"},
	{"7d", "Every 7 days", "7 days"},
	{"30d", "Every 30 days", "30 days"},
	{"off", "Off", ""},
	{"auto", "Automatic", ""},
}

func scheduleLabel(value string, age bool) string {
	for _, p := range schedulePresets {
		if p.value == value {
			if age && p.duration != "" {
				return tr(p.duration)
			}
			return tr(p.label)
		}
	}
	return value
}

func scheduleValue(text string) string {
	text = strings.TrimSpace(text)
	for _, p := range schedulePresets {
		if text == tr(p.label) || p.duration != "" && text == tr(p.duration) {
			return p.value
		}
	}
	return text
}

func scheduleEntry(value string, choices ...string) *widget.SelectEntry {
	age := slices.Contains(choices, "auto")
	labels := make([]string, len(choices))
	for i, choice := range choices {
		labels[i] = scheduleLabel(choice, age)
	}
	entry := widget.NewSelectEntry(labels)
	entry.SetText(scheduleLabel(value, age))
	return entry
}

func (u *desktopUI) editSchedule(data Overview) (fyne.CanvasObject, func()) {
	saved := app.AgentSchedule{Backup: data.BackupInterval, Verify: data.VerifyInterval, Prune: data.PruneInterval, DailyTime: data.BackupTime, ProtectionMaxAge: data.ProtectionMaxAge}
	saved.RestoreDrill, saved.SourceSnapshots = data.RestoreDrill, data.SourceSnapshots
	drillKeys := []string{"sample", "full", "sql"}
	drill := widget.NewSelect([]string{tr("Sample file"), tr("Full restore"), tr("Full restore + SQL (Docker)")}, nil)
	drill.SetSelectedIndex(max(0, slices.Index(drillKeys, saved.RestoreDrill)))
	saved.RestoreDrill = drillKeys[drill.SelectedIndex()]
	freezeKeys := []string{"off", "vss", "vss-required", "auto", "required"}
	freeze := widget.NewSelect([]string{tr("Live files"), tr("VSS with live fallback"), tr("Require VSS")}, nil)
	if i := slices.Index(freezeKeys, saved.SourceSnapshots); i >= 3 {
		freeze.Options = append(freeze.Options, "auto (legacy)", "required (legacy)")
	}
	freeze.SetSelectedIndex(max(0, slices.Index(freezeKeys, saved.SourceSnapshots)))
	saved.SourceSnapshots = freezeKeys[freeze.SelectedIndex()]
	if saved.ProtectionMaxAge == "" {
		saved.ProtectionMaxAge = "auto"
	}
	if saved.Backup == "" {
		saved.Backup = "daily"
	}
	if saved.Verify == "" {
		saved.Verify = "off"
	}
	if saved.Prune == "" {
		saved.Prune = "off"
	}
	if saved.DailyTime == "" {
		saved.DailyTime = "02:15"
	}
	automatic := widget.NewCheck(tr("Back up this plan automatically"), nil)
	automatic.SetChecked(saved.Backup != "off")
	interval := saved.Backup
	if interval == "off" {
		interval = "daily"
	}
	cadence := scheduleEntry(interval, "daily", "6h", "12h", "24h", "7d")
	clock := field(saved.DailyTime)
	clockRow := widget.NewForm(formItem(tr("Daily at (local time)"), clock))
	verify := scheduleEntry(saved.Verify, "24h", "7d", "30d", "off")
	prune := scheduleEntry(saved.Prune, "24h", "7d", "30d", "off")
	age := scheduleEntry(saved.ProtectionMaxAge, "auto", "24h", "7d", "30d", "off")
	message := readout()
	message.SetText(tr("Changes are saved automatically."))
	retry := widget.NewButton(tr("Retry"), nil)
	retry.Hide()

	draft := func() (app.AgentSchedule, error) {
		next := app.AgentSchedule{Backup: "off", Verify: scheduleValue(verify.Text), Prune: scheduleValue(prune.Text), DailyTime: saved.DailyTime, ProtectionMaxAge: scheduleValue(age.Text)}
		next.RestoreDrill = drillKeys[drill.SelectedIndex()]
		next.SourceSnapshots = freezeKeys[freeze.SelectedIndex()]
		if automatic.Checked {
			next.Backup = scheduleValue(cadence.Text)
			if next.Backup == "" || next.Backup == "off" {
				return next, errors.New(tr("enter a backup frequency such as daily or 6h"))
			}
		}
		if next.Backup == "daily" {
			next.DailyTime = strings.TrimSpace(clock.Text)
			if next.DailyTime == "" {
				return next, errors.New(tr("enter a daily time in HH:MM"))
			}
		}
		if next.Verify == "" || next.Prune == "" {
			return next, errors.New(tr("enter a verification and cleanup interval or choose off"))
		}
		if _, err := time.Parse("15:04", next.DailyTime); len(next.DailyTime) != 5 || err != nil {
			return next, errors.New(tr("daily time must be HH:MM"))
		}
		if err := next.Validate(); err != nil {
			return next, errors.New(tr("Enter an interval from 1m to 365d, for example 6h or 7d."))
		}
		return next, nil
	}

	var timer *time.Timer
	var revision uint64
	var saving, pending, closed bool
	var save func()
	save = func() {
		if saving || !pending {
			return
		}
		pending = false
		next, err := draft()
		if err != nil {
			message.SetText(tr("Schedule not saved · %s", err.Error()))
			if closed {
				u.status.SetText(message.Text)
			}
			return
		}
		if next == saved {
			message.SetText(tr("Changes are saved automatically."))
			return
		}
		var changes app.AgentSchedule
		if next.RestoreDrill != saved.RestoreDrill {
			changes.RestoreDrill = next.RestoreDrill
		}
		if next.SourceSnapshots != saved.SourceSnapshots {
			changes.SourceSnapshots = next.SourceSnapshots
		}
		if next.Backup != saved.Backup {
			changes.Backup = next.Backup
		}
		if next.DailyTime != saved.DailyTime {
			changes.DailyTime = next.DailyTime
		}
		if next.Verify != saved.Verify {
			changes.Verify = next.Verify
		}
		if next.Prune != saved.Prune {
			changes.Prune = next.Prune
		}
		if next.ProtectionMaxAge != saved.ProtectionMaxAge {
			changes.ProtectionMaxAge = next.ProtectionMaxAge
		}
		startAgent := saved.Backup == "off" && next.Backup != "off" ||
			saved.Verify == "off" && next.Verify != "off" || saved.Prune == "off" && next.Prune != "off"
		saving = true
		message.SetText(tr("Saving schedule…"))
		go func() {
			result, err := u.service.scheduleAt(data.Config, changes)
			if err == nil {
				if state, readErr := app.ReadDesktopPlan(data.Config); readErr == nil {
					u.onAgentStatus(app.Plan{Name: data.Plan, Config: data.Config}, state)
				}
			}
			entry := activityResult{When: time.Now(), Plan: displayPlan(data.Plan, data.DisplayName), PlanID: data.Plan, Operation: "Update schedule", Outcome: "Completed", Detail: result}
			if err != nil {
				entry.Outcome, entry.Detail = needsAttentionOutcome, app.DesktopErrorMessage(data.Config, err)
			}
			u.dispatch(func() {
				saving = false
				u.recordActivity(entry)
				if err != nil {
					message.SetText(tr("Schedule not saved · %s", entry.Detail))
					retry.Show()
					if closed {
						u.status.SetText(message.Text)
					}
				} else {
					saved = next
					message.SetText(tr("Schedule saved"))
					u.log("Schedule · " + result)
					if startAgent {
						u.startScheduleAgent(data.Config)
					}
				}
				save()
			})
		}()
	}
	request := func(delay time.Duration) {
		revision++
		current := revision
		if timer != nil {
			timer.Stop()
		}
		pending = false
		retry.Hide()
		if delay == 0 {
			pending = true
			save()
			return
		}
		timer = time.AfterFunc(delay, func() {
			u.dispatch(func() {
				if current == revision {
					pending = true
					save()
				}
			})
		})
	}
	updateControls := func() {
		if automatic.Checked {
			cadence.Enable()
		} else {
			cadence.Disable()
		}
		if automatic.Checked && scheduleValue(cadence.Text) == "daily" {
			clockRow.Show()
		} else {
			clockRow.Hide()
		}
	}
	updateControls()
	automatic.OnChanged = func(bool) { updateControls(); request(0) }
	cadence.OnChanged = func(string) { updateControls(); request(scheduleInputDelay) }
	clock.OnChanged = func(string) { request(scheduleInputDelay) }
	verify.OnChanged = func(string) { request(scheduleInputDelay) }
	prune.OnChanged = func(string) { request(scheduleInputDelay) }
	age.OnChanged = func(string) { request(scheduleInputDelay) }
	drill.OnChanged = func(string) { request(0) }
	freeze.OnChanged = func(string) { request(0) }
	maintenance := widget.NewForm(formItem(tr("Verify"), verify), formItem(tr("Clean up"), prune), formItem(tr("Alert if no complete point for"), age), formItem(tr("Restore during verification"), drill))
	if runtime.GOOS == "windows" {
		maintenance.Append(tr("Source consistency"), freeze)
	}
	retry.OnTapped = func() { request(0) }
	return container.NewPadded(container.NewVBox(automatic,
			widget.NewForm(formItem(tr("Frequency"), cadence)), clockRow,
			container.NewBorder(nil, nil, nil, retry, message),
			widget.NewAccordion(widget.NewAccordionItem(tr("Integrity and retention schedules"), maintenance)),
		)), func() {
			closed = true
			if revision != 0 {
				request(0)
			}
		}
}

func (u *desktopUI) startScheduleAgent(config string) {
	if u.startingScheduleAgent {
		return
	}
	u.startingScheduleAgent = true
	u.renderScheduleAgent()
	go func() {
		err := u.ensureAgent(config)
		u.dispatch(func() {
			u.startingScheduleAgent = false
			u.renderScheduleAgent()
			if err != nil {
				detail := tr("Schedule saved · Could not start the background agent") + " · " + app.DesktopErrorMessage(config, err)
				u.status.SetText(detail)
				u.message(tr("Start background agent"), errors.New(detail))
			}
		})
	}()
}
