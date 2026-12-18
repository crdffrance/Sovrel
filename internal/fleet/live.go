package fleet

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/robfig/cron/v3"
)

const StartLifetime = time.Minute
const Cooldown = 5 * time.Minute
const MinInterval = 15 * time.Minute
const MaxJobs = 128

type JobInfo struct{ ID, Kind string }
type LiveStatus struct {
	Ops                                  *Operations `json:",omitempty"`
	Binding, Grant                       string
	Schedules, Immediate, Ready, Managed bool
	Jobs                                 []JobInfo
	Revision                             int64
	Next                                 map[string]time.Time
	Current, Source, Origin, Phase       string
	Started                              time.Time
	Files                                int64
	Estimated                            bool
	Request                              int64
	Result                               string
}

func (l *LiveStatus) Accepts(job string, watch bool) bool {
	if l == nil || l.Binding == "" || len(l.Jobs) == 0 || len(l.Jobs) > MaxJobs {
		return false
	}
	if job == "" && !watch {
		return true
	}
	for _, j := range l.Jobs {
		if (job == j.ID || job == "") && (!watch || j.Kind == "files") {
			return true
		}
	}
	return false
}

type Rule struct {
	Job, Cron string
	Watch     bool
}
type Timetable struct {
	Agent, Plan, Binding string
	Revision             int64
	Rules                []Rule
	Expires              time.Time
}
type Start struct {
	Jobs                                    []string `json:",omitempty"`
	Check, Hold                             bool     `json:",omitempty"`
	Agent, Plan, Binding, Grant, Job, Nonce string
	Issued, Expires                         time.Time
	ID                                      int64
}

var numeric = regexp.MustCompile(`^[0-9*/ ,\-]{1,96}$`)
var invalid = errors.New("invalid live backup request")

func (r Rule) Next(now time.Time) (time.Time, error) {
	if r.Cron == "" && r.Watch {
		return time.Time{}, nil
	}
	if !numeric.MatchString(r.Cron) {
		return time.Time{}, invalid
	}
	schedule, err := cron.ParseStandard(r.Cron)
	if err != nil {
		return time.Time{}, invalid
	}
	spec, ok := schedule.(*cron.SpecSchedule)
	if !ok {
		return time.Time{}, invalid
	}
	// Bound the minute mask including the wrap to the following hour.
	prev := -60
	for i := 0; i < 120; i++ {
		if spec.Minute&(uint64(1)<<(i%60)) != 0 {
			if i-prev < 15 {
				return time.Time{}, invalid
			}
			prev = i
		}
	}
	next := schedule.Next(now)
	if next.IsZero() {
		return time.Time{}, invalid
	}
	return next, nil
}
func (l *LiveStatus) Valid(rules []Rule, now time.Time) bool {
	if l == nil || !l.Schedules || len(rules) > MaxJobs+1 {
		return false
	}
	seen := map[string]bool{}
	for _, r := range rules {
		if !l.Accepts(r.Job, r.Watch) || seen[r.Job] {
			return false
		}
		if _, err := r.Next(now); err != nil {
			return false
		}
		seen[r.Job] = true
	}
	return true
}
func signLive(key *mldsa.PrivateKey, context string, v any) (Signed, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return Signed{}, e
	}
	sig, e := key.Sign(rand.Reader, b, &mldsa.Options{Context: context})
	return Signed{b, sig}, e
}
func (s Signed) verifyLive(pub []byte, context string, v any) bool {
	k, e := mldsa.NewPublicKey(mldsa.MLDSA65(), pub)
	return e == nil && mldsa.Verify(k, s.Payload, s.Signature, &mldsa.Options{Context: context}) == nil && Decode(bytes.NewReader(s.Payload), v) == nil
}
func (t Timetable) Sign(k *mldsa.PrivateKey) (Signed, error) {
	return signLive(k, "sovrel-timetable-v1", t)
}
func (x Start) Sign(k *mldsa.PrivateKey) (Signed, error) {
	// An empty batch must not disappear during JSON serialization and
	// inadvertently turn into a whole-plan start.
	if x.Jobs != nil && len(x.Jobs) == 0 {
		return Signed{}, invalid
	}
	return signLive(k, "sovrel-start-v1", x)
}
func (s Signed) Timetable(pub []byte, id string, now time.Time) (Timetable, error) {
	var t Timetable
	if !s.verifyLive(pub, "sovrel-timetable-v1", &t) || t.Agent != id || t.Plan == "" || t.Binding == "" || t.Revision <= 0 || !t.Expires.After(now) || t.Expires.After(now.Add(31*24*time.Hour)) {
		return Timetable{}, invalid
	}
	return t, nil
}
func (s Signed) Start(pub []byte, id string, now time.Time) (Start, error) {
	var x Start
	if !s.verifyLive(pub, "sovrel-start-v1", &x) || x.Agent != id || x.Plan == "" || x.Binding == "" || x.Grant == "" || x.ID <= 0 || len(x.Nonce) < 20 || x.Issued.After(now) || !x.Expires.After(now) || x.Expires.Sub(x.Issued) > StartLifetime {
		return Start{}, invalid
	}
	return x, nil
}
