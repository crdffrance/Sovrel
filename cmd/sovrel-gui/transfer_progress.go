package main

import (
	"fmt"
	"math"
	"time"

	"sovrel.local/sovrel/internal/app"
)

func transferSummary(p app.OperationProgress, bytesPerSecond float64) string {
	if bytesPerSecond < 1 {
		return ""
	}
	var done, total int64
	var unit string
	switch p.Phase {
	case app.PhaseBackup:
		done, total, unit = p.Done, p.Total, "processed"
	case app.PhaseRestore:
		done, total, unit = p.BytesDone, p.BytesTotal, "written"
	default:
		return ""
	}
	text := displayBytes(int64(bytesPerSecond)) + "/s " + unit
	if total > done {
		seconds := float64(total-done) / bytesPerSecond
		text += " · " + transferTimeLeft(seconds)
	}
	return text
}

func transferTimeLeft(seconds float64) string {
	if seconds > (7 * 24 * time.Hour).Seconds() {
		return "More than 7 days left in this step"
	}
	remaining := int(math.Ceil(seconds))
	switch {
	case remaining >= 24*3600:
		return fmt.Sprintf("About %dd %dh left in this step", remaining/(24*3600), remaining/3600%24)
	case remaining >= 3600:
		return fmt.Sprintf("About %dh %dm left in this step", remaining/3600, remaining/60%60)
	case remaining >= 60:
		return fmt.Sprintf("About %dm %ds left in this step", remaining/60, remaining%60)
	default:
		return fmt.Sprintf("About %ds left in this step", remaining)
	}
}
