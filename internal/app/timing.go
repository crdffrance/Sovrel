package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type TimingControls struct {
	WatchPaths     []string
	PauseOnBattery bool
	RateHours      string
}
type rateHours struct{ start, end int }

func parseRateHours(s string) (rateHours, error) {
	if s == "" {
		return rateHours{}, nil
	}
	a, b, _ := strings.Cut(s, "-")
	x, e1 := time.Parse("15:04", a)
	y, e2 := time.Parse("15:04", b)
	if len(s) != 11 || e1 != nil || e2 != nil || x.Equal(y) {
		return rateHours{}, errors.New("use HH:MM-HH:MM with different local times, or leave blank")
	}
	return rateHours{x.Hour()*60 + x.Minute(), y.Hour()*60 + y.Minute()}, nil
}
func (h rateHours) active(now time.Time) bool {
	n := now.Hour()*60 + now.Minute()
	if h.start < h.end {
		return n >= h.start && n < h.end
	}
	return n >= h.start || n < h.end
}
func onBattery(ctx context.Context) bool {
	switch runtime.GOOS {
	case "windows":
		return windowsBattery()
	case "linux":
		matches, _ := filepath.Glob("/sys/class/power_supply/*/status")
		for _, file := range matches {
			status, _ := os.ReadFile(file)
			if strings.TrimSpace(string(status)) == "Discharging" {
				return true
			}
		}
	case "darwin":
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := exec.CommandContext(probe, "/usr/bin/pmset", "-g", "batt").Output()
		return err == nil && strings.Contains(string(raw), "Battery Power")
	}
	return false
}
