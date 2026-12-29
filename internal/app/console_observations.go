package app

import (
	"crypto/x509"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/space"
)

// Labels are explicitly chosen on the host. A renamed or removed job cannot
// accidentally publish its config name, path or DSN via this file.
type taskAliases struct {
	Agent string
	Names map[string]string
}

func labelCommand(base string, a connection, args []string, out io.Writer) error {
	if len(args) != 3 || !slices.Contains(a.Plans, args[0]) || args[2] != "--clear" && !fleet.DisplayName(args[2]) {
		return errPolicy
	}
	i, err := strconv.Atoi(args[1])
	if err != nil || i < 1 {
		return errPolicy
	}
	path, err := PlanConfigPath(base, args[0])
	if err != nil || checkSystemAgentPlanAccess(base, path) != nil {
		return errPolicy
	}
	c, err := readConfig(path)
	if err != nil {
		return err
	}
	l := catalog(base, args[0], c, a)
	if l == nil || i > len(l.Jobs) {
		return errPolicy
	}
	var aliases taskAliases
	file := base + ".labels"
	if err = privateRead(file, &aliases); err != nil && !os.IsNotExist(err) {
		return err
	}
	if aliases.Agent != a.ID || aliases.Names == nil {
		aliases = taskAliases{a.ID, map[string]string{}}
	}
	id := l.Jobs[i-1].ID
	if args[2] == "--clear" {
		delete(aliases.Names, id)
	} else {
		aliases.Names[id] = args[2]
	}
	if err = privateWrite(file, aliases); err != nil {
		return err
	}
	fmt.Fprintln(out, "Display label updated.")
	return nil
}

type capacitySample struct{ Day, FreeMiB int64 }

func capacityTrend(series []capacitySample, sample capacitySample) ([]capacitySample, int64) {
	var rows []capacitySample
	for _, s := range series {
		if s.Day >= sample.Day-14 && s.Day < sample.Day && s.FreeMiB >= 0 && s.FreeMiB < 1<<45 && (len(rows) == 0 || s.Day > rows[len(rows)-1].Day) {
			rows = append(rows, s)
		}
	}
	rows = append(rows, sample)
	if len(rows) < 4 {
		return rows, 0
	}
	delta := rows[0].FreeMiB - sample.FreeMiB
	if delta <= 0 {
		return rows, 0
	}
	// A median of pairwise daily losses resists one staging spike or
	// an atypical first sample. Consider recent acceleration separately.
	if sample.FreeMiB > rows[len(rows)-2].FreeMiB {
		return rows, 0
	}
	rate := func(window []capacitySample) float64 {
		var rates []float64
		for i, a := range window {
			for _, b := range window[i+1:] {
				rates = append(rates, float64(a.FreeMiB-b.FreeMiB)/float64(b.Day-a.Day))
			}
		}
		slices.Sort(rates)
		return rates[(len(rates)-1)/2]
	}
	daily := max(rate(rows), rate(rows[max(0, len(rows)-5):]))
	if daily <= 0 {
		return rows, 0
	}
	return rows, max(1, int64(math.Ceil(float64(sample.FreeMiB)/daily)))
}
func observeCapacity(c Config, o *fleet.Operations, now time.Time) {
	b, err := space.Available(c.CacheDir)
	if err != nil {
		return
	}
	n := int64(b >> 20)
	o.FreeMiB = &n
	var rows []capacitySample
	if readSummary(c, "cache-capacity", &rows) != nil {
		return
	}
	day := now.Unix() / 86400
	// Compare daily samples only. Temporary SQL staging during a backup
	// must not be extrapolated into sustained disk usage.
	fresh := len(rows) == 0 || rows[len(rows)-1].Day != day
	if !fresh {
		n0 := rows[len(rows)-1].FreeMiB
		if n0 < 0 || n0 >= 1<<45 {
			return
		}
		rows, o.DaysLeft = capacityTrend(rows, capacitySample{day, n0})
		return
	}
	if o.Run != nil {
		return
	}
	rows, o.DaysLeft = capacityTrend(rows, capacitySample{day, n})
	_ = writeSummary(c, "cache-capacity", rows)
}
func observerDetails(base string, a connection, c Config, l *fleet.LiveStatus, s daemonState, o *fleet.Operations) {
	now := time.Now()
	_, o.UTCOffset = now.Zone()
	_, end := now.ZoneBounds()
	if !end.IsZero() && end.Before(now.AddDate(0, 3, 0)) {
		o.Transition = end.Unix()
		_, o.NewOffset = end.Zone()
	}
	if leaf, err := x509.ParseCertificate(a.Certificate); err == nil {
		o.CertificateEnd = leaf.NotAfter.UTC()
	}
	if b := s.BackupProgress; s.Running == "backup" && b != nil {
		o.Forecast = b.forecastAt(now)
		o.Reused = max(0, b.Reused)
		o.Saved = max(0, b.Saved)
		o.SQLExported = max(0, b.SQLExported)
	}
	var aliases taskAliases
	if privateRead(base+".labels", &aliases) == nil && aliases.Agent == a.ID {
		for _, j := range l.Jobs {
			if alias := aliases.Names[j.ID]; fleet.DisplayName(alias) {
				if o.Labels == nil {
					o.Labels = map[string]string{}
				}
				o.Labels[j.ID] = alias
			}
		}
	}
	observeCapacity(c, o, now)
}
