package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

var logPrefix = regexp.MustCompile(`^[A-Z]{4}\[\d+\]\s*`)

func cleanOperationLine(line string) string {
	return strings.TrimSpace(logPrefix.ReplaceAllString(line, ""))
}

func displayTime(value string) string {
	if value == "" || value == "never" {
		return "Not yet"
	}
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.Local().Format("2 Jan 2006 at 15:04")
	}
	return value
}

func statusFields(status string) map[string]string {
	fields := make(map[string]string)
	for _, line := range strings.Split(status, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok && (key == "last_error" || key == "last_verify_error" || key == "last_prune_error") {
			fields[key] = value
			continue
		}
		for _, token := range strings.Fields(line) {
			if key, value, ok := strings.Cut(token, "="); ok {
				fields[key] = value
			}
		}
	}
	return fields
}

type sourceRow struct{ name, path string }

func parseSources(output string) []sourceRow {
	var rows []sourceRow
	for _, line := range strings.Split(output, "\n") {
		name, path, ok := strings.Cut(line, "\t")
		if !ok || name == "BACKUP NAME" || name == "" || path == "" {
			continue
		}
		rows = append(rows, sourceRow{name: name, path: path})
	}
	return rows
}

func snapshotJobLabel(job, sources string) string {
	rows := parseSources(sources)
	var selected string
	for _, row := range rows {
		if row.name != job {
			continue
		}
		if selected != "" {
			return job // A legacy backup can contain several directories.
		}
		selected = row.path
	}
	if selected == "" {
		// A removed folder keeps its restore points. Decode the generated
		// backup name so those points remain recognizable in the picker.
		if strings.HasPrefix(job, "fs-") {
			if at := strings.LastIndexByte(job, '-'); at > 3 && len(job)-at-1 == 8 {
				if _, err := hex.DecodeString(job[at+1:]); err == nil {
					return job[3:at]
				}
			}
		}
		return job // Database backup or a custom name.
	}
	name := filepath.Base(selected)
	for _, row := range rows {
		if row.name != job && filepath.Base(row.path) == name {
			return selected
		}
	}
	return name
}

func databaseCount(output string) int {
	count := 0
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "\t") && !strings.HasPrefix(line, "BACKUP NAME\t") {
			count++
		}
	}
	return count
}

func databaseSummary(output string) string {
	var rows []string
	for _, line := range strings.Split(output, "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) == 3 && parts[0] != "BACKUP NAME" {
			rows = append(rows, parts[0]+" · "+parts[1]+" · "+parts[2])
		}
	}
	if len(rows) == 0 {
		return "No databases added."
	}
	return strings.Join(rows, "\n")
}

func friendlyOperationResult(output string) string {
	var snapshots []string
	var last string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var result struct {
			Job      string `json:"Job"`
			Snapshot string `json:"Snapshot"`
			Stats    struct {
				Files                 int64 `json:"files"`
				UploadedContentBytes  int64 `json:"uploaded_content_bytes"`
				UploadedMetadataBytes int64 `json:"uploaded_metadata_bytes"`
			} `json:"Stats"`
		}
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &result) == nil && result.Snapshot != "" {
			bytes := result.Stats.UploadedContentBytes + result.Stats.UploadedMetadataBytes
			snapshots = append(snapshots, fmt.Sprintf("%s saved · %d files · %s uploaded", result.Job, result.Stats.Files, displayBytes(bytes)))
			continue
		}
		last = cleanOperationLine(line)
	}
	if len(snapshots) > 0 {
		return strings.Join(snapshots, "; ")
	}
	if last != "" {
		return last
	}
	return "Finished"
}

func displayBytes(value int64) string {
	if value < 1024 {
		return fmt.Sprintf("%d B", value)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	number := float64(value)
	for _, unit := range units {
		number /= 1024
		if number < 1024 || unit == "TiB" {
			return fmt.Sprintf("%.1f %s", number, unit)
		}
	}
	return fmt.Sprintf("%d B", value)
}

func latestBackup(snapshots, sources string) string {
	for _, line := range strings.Split(snapshots, "\n") {
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) == 4 {
			return snapshotJobLabel(parts[3], sources) + " · " + displayTime(parts[1])
		}
	}
	return "No backups yet"
}

func (u *desktopUI) renderSetupRequired(plan string) {
	u.scheduleLoaded = false
	u.backupButton.Disable()
	u.protectionCard.SetTitle("Complete setup to protect this plan")
	u.protectionDetail.SetText("Choose a folder and destination, then initialize the repository.")
	u.lastBackup.SetText("No backups yet")
	u.nextBackup.SetText("Schedule not active")
	u.integrity.SetText("Not verified yet")
	u.sourceCount.SetText("No folders added")
	u.sources.SetText("")
	u.databases.SetText("No databases added.")
	u.agentStatus.SetText("Background agent status will appear after setup.")
	u.agentText.SetText("")
	u.statusText.SetText("Plan: " + plan + "\nSetup required")
	u.folderRows.RemoveAll()
	u.folderRows.Add(widget.NewLabel("No folders added yet. Choose a folder during setup."))
	u.folderRows.Refresh()
}

func (u *desktopUI) renderOverview(data Overview) {
	rows := parseSources(data.Sources)
	u.sources.SetText(data.Sources)
	u.lastBackup.SetText(latestBackup(data.Snapshots, data.Sources))
	agent := statusFields(data.Agent)
	status := statusFields(data.Status)
	if !u.scheduleLoaded && u.scheduleBackup != nil {
		for _, setting := range []struct {
			entry *widget.SelectEntry
			key   string
		}{{u.scheduleBackup, "backup_interval"}, {u.scheduleVerify, "verify_interval"}, {u.schedulePrune, "prune_interval"}} {
			if value := agent[setting.key]; value != "" {
				setting.entry.SetText(value)
			}
		}
		if value := agent["backup_time"]; value != "" {
			u.scheduleTime.SetText(value)
		}
		u.scheduleLoaded = true
	}
	if agent["backup_interval"] == "off" {
		u.nextBackup.SetText("Automatic backups are off")
	} else if strings.HasPrefix(agent["daemon"], "running") {
		u.nextBackup.SetText(displayTime(agent["next_backup"]))
	} else {
		u.nextBackup.SetText("Automatic backup is off")
	}
	if agent["last_error"] != "" {
		u.nextBackup.SetText("Backup needs attention · " + agent["last_error"])
	}
	verification := displayTime(status["last_complete_verification"])
	switch {
	case status["integrity_failure"] == "true":
		u.integrity.SetText("Integrity failure · check Activity")
	case status["cycle_overdue"] == "true":
		u.integrity.SetText("Verification overdue")
	case verification == "Not yet":
		u.integrity.SetText("Not verified yet")
	default:
		u.integrity.SetText("Verified " + verification)
	}
	dbCount := databaseCount(data.Databases)
	u.sourceCount.SetText(fmt.Sprintf("%d folder%s · %d database%s", len(rows), plural(len(rows)), dbCount, plural(dbCount)))
	if u.busy || len(rows)+dbCount == 0 {
		u.backupButton.Disable()
	} else {
		u.backupButton.Enable()
	}
	scheduled := strings.HasPrefix(agent["daemon"], "running") && agent["backup_interval"] != "off"
	switch {
	case data.Error != "" || status["integrity_failure"] == "true" || agent["last_error"] != "":
		u.protectionCard.SetTitle("Protection needs attention")
		u.protectionDetail.SetText("Review the issue in Activity before relying on the next backup.")
	case len(rows)+dbCount == 0:
		u.protectionCard.SetTitle("Choose what to protect")
		u.protectionDetail.SetText("Add a folder to create your first backup.")
	case latestBackup(data.Snapshots, data.Sources) == "No backups yet":
		u.protectionCard.SetTitle("Ready for the first backup")
		u.protectionDetail.SetText(u.sourceCount.Text + " · Run a backup now to create a restore point.")
	case scheduled:
		u.protectionCard.SetTitle("Automatic backups are running")
		u.protectionDetail.SetText(u.sourceCount.Text + " · Next backup " + displayTime(agent["next_backup"]))
	default:
		u.protectionCard.SetTitle("Restore points are available")
		u.protectionDetail.SetText(u.sourceCount.Text + " · Automatic backups are off for this plan.")
	}
	u.statusText.SetText(fmt.Sprintf("Plan: %s\nDestination: %s\nLast complete verification: %s\nRepository integrity: %s", data.Plan, data.Destination, verification, map[bool]string{true: "Needs attention", false: "Healthy"}[status["integrity_failure"] == "true"]))
	if data.Error != "" {
		u.statusText.SetText("Needs attention: " + data.Error)
	}
	agentDetail := "Stopped. Enable the agent to run backups automatically."
	if strings.HasPrefix(agent["daemon"], "running") {
		if agent["backup_interval"] == "off" {
			agentDetail = "Running · file backups paused; checks and cleanup follow their schedule."
		} else {
			agentDetail = "Running · next backup " + displayTime(agent["next_backup"])
		}
	}
	u.agentStatus.SetText(agentDetail)
	if agent["last_success"] != "" {
		agentDetail += "\nLast successful run: " + displayTime(agent["last_success"])
	}
	if agent["last_error"] != "" {
		agentDetail += "\nLast error: " + agent["last_error"]
	}
	u.agentText.SetText(agentDetail)
	u.folderRows.RemoveAll()
	if len(rows) == 0 {
		u.folderRows.Add(widget.NewLabel("No folders added yet. Choose a folder below to protect it."))
	}
	for _, row := range rows {
		selected := row.path
		button := widget.NewButton(filepath.Base(row.path), func() { u.folderPath.SetText(selected) })
		u.folderRows.Add(container.NewBorder(nil, nil, button, nil, widget.NewLabel(row.path)))
	}
	u.folderRows.Refresh()
}

func plural(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}
