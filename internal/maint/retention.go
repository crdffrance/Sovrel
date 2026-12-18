package maint

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// RetentionTiers keeps one point in each of the trailing UTC calendar periods.
// A zero count disables that tier. Weeks start on Monday.
type RetentionTiers struct {
	Daily   int `yaml:"daily"`
	Weekly  int `yaml:"weekly"`
	Monthly int `yaml:"monthly"`
}

func (t RetentionTiers) Validate() error {
	if t == (RetentionTiers{}) {
		return errors.New("enable at least one retention tier")
	}
	if t.Daily < 0 || t.Daily > 3650 || t.Weekly < 0 || t.Weekly > 520 || t.Monthly < 0 || t.Monthly > 1200 {
		return errors.New("retention tier counts must be between zero and 3650 daily, 520 weekly, or 1200 monthly")
	}
	return nil
}

type RetentionPolicy struct {
	Reviewed   []string
	Days       map[string]int
	Tiers      *RetentionTiers
	TieredJobs map[string]bool
	Pinned     []string
}

type retentionPoint struct {
	id, job string
	date    time.Time
	partial bool
	kept    string // already kept, and its live chunks were recorded during the scan
}

func newerPoint(a, b retentionPoint) bool {
	return b.id == "" || a.date.After(b.date) || (a.date.Equal(b.date) && a.id > b.id)
}

type retentionBucket struct {
	job, tier string
	start     time.Time
}

type retentionSelection struct {
	policy           RetentionPolicy
	now              time.Time
	first            [3]time.Time
	pinned           map[string]bool
	latest, complete map[string]retentionPoint
	buckets          map[retentionBucket]retentionPoint
	points           []retentionPoint
}

func newRetentionSelection(policy RetentionPolicy, now time.Time) (*retentionSelection, error) {
	for job, days := range policy.Days {
		if days < 0 || days > 36500 {
			return nil, fmt.Errorf("invalid retention for %s", job)
		}
	}
	s := &retentionSelection{
		policy: policy, now: now.UTC(), pinned: make(map[string]bool),
		latest: make(map[string]retentionPoint), complete: make(map[string]retentionPoint),
		buckets: make(map[retentionBucket]retentionPoint),
	}
	for _, id := range policy.Pinned {
		s.pinned[id] = true
	}
	if policy.Tiers != nil {
		if err := policy.Tiers.Validate(); err != nil {
			return nil, err
		}
		day, week, month := retentionPeriods(s.now)
		if policy.Tiers.Daily > 0 {
			s.first[0] = day.AddDate(0, 0, 1-policy.Tiers.Daily)
		}
		if policy.Tiers.Weekly > 0 {
			s.first[1] = week.AddDate(0, 0, 7*(1-policy.Tiers.Weekly))
		}
		if policy.Tiers.Monthly > 0 {
			s.first[2] = month.AddDate(0, 1-policy.Tiers.Monthly, 0)
		}
	}
	return s, nil
}

func retentionPeriods(date time.Time) (day, week, month time.Time) {
	date = date.UTC()
	day = date.Truncate(24 * time.Hour)
	week = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	month = time.Date(date.Year(), date.Month(), 1, 0, 0, 0, 0, time.UTC)
	return day, week, month
}

// observe returns whether the point's chunks can be counted immediately.
func (s *retentionSelection) observe(host string, snap model.Snapshot) bool {
	days, configured := s.policy.Days[snap.Job]
	p := retentionPoint{id: snap.ID, job: snap.Job, date: snap.Created.UTC(), partial: snap.OmittedEntries() != 0}
	switch {
	case s.pinned[p.id]:
		p.kept = "pinned"
	case snap.Host != host:
		p.kept = "another host (" + snap.Host + ")"
	case !configured:
		p.kept = "source outside this policy"
	case days == 0:
		p.kept = "kept indefinitely"
	}
	if snap.Host != host || days == 0 {
		s.points = append(s.points, p)
		return true
	}
	// An anomalous timestamp is protected separately. It cannot displace
	// the latest point or latest complete point on the corrected clock.
	if p.date.After(s.now) {
		if p.kept == "" {
			p.kept = "future timestamp"
		}
		s.points = append(s.points, p)
		return true
	}
	if newerPoint(p, s.latest[p.job]) {
		s.latest[p.job] = p
	}
	if !p.partial && newerPoint(p, s.complete[p.job]) {
		s.complete[p.job] = p
	}
	switch {
	case s.policy.Tiers != nil && s.policy.TieredJobs[p.job]:
		day, week, month := retentionPeriods(p.date)
		for i, start := range [3]time.Time{day, week, month} {
			if s.first[i].IsZero() || start.Before(s.first[i]) {
				continue
			}
			key := retentionBucket{p.job, [3]string{"daily", "weekly", "monthly"}[i], start}
			old := s.buckets[key]
			if old.id == "" || old.partial && !p.partial || old.partial == p.partial && newerPoint(p, old) {
				s.buckets[key] = p
			}
		}
	case p.kept == "" && !p.date.Before(s.now.AddDate(0, 0, -days)):
		p.kept = "within retention window"
	}
	s.points = append(s.points, p)
	return p.kept != ""
}

func (s *retentionSelection) decide(w io.Writer, apply bool) (retained, expires []string, err error) {
	tiers := make(map[string][]string)
	for key, point := range s.buckets {
		tiers[point.id] = append(tiers[point.id], key.tier)
	}
	slices.SortFunc(s.points, func(a, b retentionPoint) int {
		if order := b.date.Compare(a.date); order != 0 {
			return order
		}
		return strings.Compare(a.id, b.id)
	})
	for _, p := range s.points {
		reason := p.kept
		switch {
		case reason != "":
		case p.id == s.complete[p.job].id:
			reason = "latest complete point"
		case p.id == s.latest[p.job].id:
			reason = "latest point"
		case len(tiers[p.id]) > 0:
			labels := tiers[p.id]
			slices.Sort(labels)
			reason = strings.Join(labels, ", ")
		}
		if reason == "" {
			expires = append(expires, p.id)
			if _, err := fmt.Fprintf(w, "expire snapshot %s\t%s\t%s\toutside retention policy\n", p.id, p.date.Format(time.RFC3339), p.job); err != nil {
				return nil, nil, err
			}
			continue
		}
		if p.kept == "" {
			retained = append(retained, p.id)
		}
		if !apply || p.kept == "" {
			if _, err := fmt.Fprintf(w, "keep snapshot %s\t%s\t%s\t%s\n", p.id, p.date.Format(time.RFC3339), p.job, reason); err != nil {
				return nil, nil, err
			}
		}
	}
	return retained, expires, nil
}
