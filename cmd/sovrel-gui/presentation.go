package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"sovrel.local/sovrel/internal/app"
)

var logPrefix = regexp.MustCompile(`^[A-Z]{4}\[\d+\]\s*`)

func cleanOperationLine(line string) string {
	return strings.TrimSpace(logPrefix.ReplaceAllString(line, ""))
}

func snapshotJobLabel(job string, rows []app.DesktopSource) string {
	var selected string
	for _, row := range rows {
		if row.Job != job {
			continue
		}
		if selected != "" {
			return job // A legacy backup can contain several directories.
		}
		selected = row.Path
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
		if row.Job != job && filepath.Base(row.Path) == name {
			return selected
		}
	}
	return name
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
			snapshots = append(snapshots, tr("%s saved", result.Job)+" · "+countLabel(result.Stats.Files, "file")+" · "+tr("%s uploaded", displayBytes(bytes)))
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
	return tr("Finished")
}

func displayBytes(value int64) string {
	return localizedBytes(value, desktopMessages["@locale"])
}

func localizedBytes(value int64, locale string) string {
	units := [...]string{"B", "KiB", "MiB", "GiB", "TiB"}
	if locale == "fr" {
		units = [...]string{"o", "Kio", "Mio", "Gio", "Tio"}
	}
	if value < 1024 {
		return fmt.Sprintf("%d %s", value, units[0])
	}
	number, unit := float64(value), 0
	for number >= 1024 && unit < len(units)-1 {
		number /= 1024
		unit++
	}
	text := fmt.Sprintf("%.1f %s", number, units[unit])
	switch locale {
	case "fr", "es", "de", "it", "pt", "nl", "pl", "sv", "uk":
		return strings.Replace(text, ".", ",", 1)
	}
	return text
}
