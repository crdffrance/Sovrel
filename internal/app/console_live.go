package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/fleet"
)

type liveProfileKey struct{}
type liveSelectionKey struct{}
type liveSelection struct {
	Binding, Job string
	Jobs         map[string]bool
	Check, Hold  bool
}
type localControls struct {
	Omissions             bool   `json:",omitempty"`
	FullPaths             bool   `json:",omitempty"`
	Names                 bool   `json:",omitempty"`
	Explore               string `json:",omitempty"`
	Agent, Grant          string
	Tables                bool   `json:",omitempty"`
	Updates               string `json:",omitempty"`
	Schedules             bool
	Discovery, Protection bool `json:",omitempty"`
}

func pairingControls(a connection) localControls {
	g := localControls{Agent: a.ID}
	if !a.ObserveOnly {
		g.Schedules, g.Discovery, g.Protection = true, true, true
		g.Updates, g.Grant = rand.Text(), rand.Text()
	}
	return g
}

func controls(base string, a connection) localControls {
	var g localControls
	err := privateRead(base+".controls", &g)
	if err == nil && g.Agent == a.ID {
		return g
	}
	return localControls{Agent: a.ID, Schedules: (os.IsNotExist(err) || err == nil) && !a.ObserveOnly}
}

func (g localControls) describe(out io.Writer) {
	fmt.Fprintf(out, "schedules=%t immediate=%t\n", g.Schedules, g.Grant != "")
	fmt.Fprintf(out, "discovery=%t protection=%t\n", g.Discovery, g.Protection)
	fmt.Fprintf(out, "updates=%t\n", g.Updates != "")
	fmt.Fprintf(out, "names=%t\nfull_paths=%t\n", g.Names, g.Names && g.FullPaths)
	fmt.Fprintf(out, "omissions=%t\n", g.Omissions && g.Explore != "")
	fmt.Fprintf(out, "explore=%t\n", g.Explore != "")
	fmt.Fprintf(out, "tables=%t\n", g.Tables)
}

func controlCommand(base string, a connection, args []string, out io.Writer) error {
	g := controls(base, a)
	if len(args) > 0 && args[0] == "label" {
		return labelCommand(base, a, args[1:], out)
	}
	if len(args) != 0 {
		full := len(args) == 2 && args[0] == "names" && args[1] == "full"
		if len(args) != 2 || (args[0] != "details" && args[0] != "all" && args[0] != "schedules" && args[0] != "immediate" && args[0] != "discovery" && args[0] != "protection" && args[0] != "updates" && args[0] != "names" && args[0] != "explore" && args[0] != "omissions" && args[0] != "tables") || (args[1] != "on" && args[1] != "off" && !full) {
			return errors.New("agent control [all|details|schedules|immediate|discovery|protection|updates|tables|names|explore|omissions on|off] or agent control names full")
		}
		on := args[1] == "on"
		if args[0] == "omissions" {
			if on && (a.ObserveOnly || g.Explore == "") {
				return errors.New("enable catalog access locally before sharing omitted paths")
			}
			g.Omissions = on
			// Invalidate pending pages and tickets after any change of consent.
			if g.Explore != "" {
				g.Explore = rand.Text()
			}
		} else if args[0] == "details" {
			// Explicit local consent. Do not refresh unrelated action grants.
			if on && a.ObserveOnly {
				return errors.New("source details require a managed console connection")
			}
			g.Names, g.FullPaths, g.Tables = on, on, on
			if !on {
				g.Explore = ""
				g.Omissions = false
			} else if g.Explore == "" {
				g.Explore = rand.Text()
			}
		} else if args[0] == "all" {
			omissions := g.Omissions
			tables, explore, names, paths := g.Tables, g.Explore, g.Names, g.FullPaths
			g = pairingControls(connection{ID: a.ID, ObserveOnly: !on})
			g.Tables = on && tables
			g.Names = on && names
			g.FullPaths = g.Names && paths
			if on {
				g.Explore = explore
				g.Omissions = omissions
			}
		} else if args[0] == "names" {
			if (on || full) && a.ObserveOnly {
				return errors.New("source details require a managed console connection")
			}
			g.Names = on || full
			g.FullPaths = full
		} else if args[0] == "explore" {
			g.Explore = ""
			g.Omissions = false
			if on && !a.ObserveOnly {
				g.Explore = rand.Text()
			}
		} else if args[0] == "tables" {
			g.Tables = on
		} else if args[0] == "updates" {
			g.Updates = ""
			if on {
				g.Updates = rand.Text()
			}
		} else if args[0] == "discovery" {
			g.Discovery = on
		} else if args[0] == "protection" {
			g.Protection = on
		} else if args[0] == "schedules" {
			g.Schedules = on
		} else {
			g.Grant = ""
			if on {
				g.Grant = rand.Text()
			}
		}
		if err := privateWrite(base+".controls", g); err != nil {
			return err
		}
	}
	g.describe(out)
	if len(args) == 0 {
		for _, plan := range a.Plans {
			path, err := PlanConfigPath(base, plan)
			if err != nil || checkSystemAgentPlanAccess(base, path) != nil {
				continue
			}
			c, err := readConfig(path)
			if err != nil {
				continue
			}
			l := catalog(base, plan, c, a)
			if l == nil {
				continue
			}
			for i, j := range l.Jobs {
				fmt.Fprintf(out, "%s #%d %s %s %q\n", plan, i+1, j.Kind, j.ID[:8], c.Jobs[i].Name)
			}
		}
	}
	return nil
}

// The opaque identifiers cannot be used to guess a path or a database name.
// Changes to local targets invalidate previously issued backup permissions.
func catalog(base, plan string, c Config, a connection) *fleet.LiveStatus {
	g := controls(base, a)
	digest := func(v string) string {
		mac := hmac.New(sha256.New, a.Seed)
		fmt.Fprintf(mac, "sovrel-catalog-v1\x00%s\x00%s\x00%s", a.ID, plan, v)
		return hex.EncodeToString(mac.Sum(nil))[:32]
	}
	l := &fleet.LiveStatus{Binding: digest("plan:" + binding(c)), Managed: !a.ObserveOnly, Schedules: g.Schedules, Immediate: g.Grant != ""}
	if l.Immediate {
		l.Grant = digest("grant:" + g.Grant)
	}
	if len(c.Jobs) > fleet.MaxJobs {
		return nil
	}
	for _, j := range c.Jobs {
		l.Jobs = append(l.Jobs, fleet.JobInfo{ID: digest("job:" + j.Name), Kind: consoleKind(j)})
	}
	return l
}

type ruleClock struct {
	Rule              fleet.Rule
	Next, Last, Dirty time.Time
}
type liveState struct {
	Agent, Binding         string
	Revision, Request      int64
	Expires, Started       time.Time
	Result, Source, Origin string
	Clocks                 map[string]ruleClock
}

func liveReport(base string, a connection, c Config, s daemonState, p *fleet.Status) {
	l := catalog(base, p.Name, c, a)
	if l == nil {
		return
	}
	l.Ops = operationalStatus(base, a, c, l, s)
	p.Live = l
	l.Ready = s.PID != 0 && p.Task == "" && p.Settings.Backup != "off" && !c.PauseUntil.After(time.Now()) && s.BackupDeferred == "" && p.Issue != "source"
	if s.Live.Agent == a.ID {
		l.Request, l.Result = s.Live.Request, s.Live.Result
		if s.Live.Binding == l.Binding && l.Schedules && s.Live.Expires.After(time.Now().Add(time.Hour)) {
			l.Revision = s.Live.Revision
			l.Next = map[string]time.Time{}
			for id, clock := range s.Live.Clocks {
				if !clock.Next.IsZero() {
					l.Next[id] = clock.Next
				}
			}
		}
	}
	if p.Task == "backup" {
		l.Started, l.Origin, l.Source = s.Live.Started, s.Live.Origin, s.Live.Source
		if l.Origin == "" {
			l.Started, l.Origin = s.LastAttempt, "local"
		}
		// An operation started before pairing has no job-bound trace.
		// Match the terminal to the original start, without inventing steps.
		if l.Ops.Run == nil && l.Origin == "local" && !l.Started.IsZero() {
			l.Ops.Run = &fleet.Run{Task: "backup", At: l.Started.UTC(), Total: len(c.Jobs)}
			l.Ops.Run.Add(l.Started, "start", "", 0)
		}
		if b := s.BackupProgress; b != nil {
			l.Phase, l.Files, l.Estimated = string(b.Phase), b.Files, b.Estimated
			if l.Ops.Forecast != nil {
				l.Ops.FileMetrics = b.fileMetricsAt(time.Now())
			}
			for i, j := range c.Jobs {
				if j.Name == b.Job {
					l.Current = l.Jobs[i].ID
					break
				}
			}
		}
	}
}

// No immediate request is queued on disk. A successful claim is durable
// before invoking the engine. A process restart can only drop a request.
var liveMail = struct {
	sync.Mutex
	pending map[string]fleet.Signed
	wake    map[string]chan struct{}
}{pending: map[string]fleet.Signed{}, wake: map[string]chan struct{}{}}

func notifyLive(path string, start *fleet.Signed) {
	liveMail.Lock()
	defer liveMail.Unlock()
	if start != nil {
		liveMail.pending[path] = *start
	}
	select {
	case liveMail.wake[path] <- struct{}{}:
	default:
	}
}
func registerLive(path string) func() {
	liveMail.Lock()
	defer liveMail.Unlock()
	liveMail.wake[path] = make(chan struct{}, 1)
	return func() {
		liveMail.Lock()
		defer liveMail.Unlock()
		delete(liveMail.wake, path)
		delete(liveMail.pending, path)
	}
}
func liveSignal(path string) <-chan struct{} {
	liveMail.Lock()
	defer liveMail.Unlock()
	return liveMail.wake[path]
}

func deliverLive(base string, a connection, answer fleet.Answer, now time.Time) error {
	for _, signed := range answer.Automation {
		t, err := signed.Timetable(a.Signer, a.ID, now)
		if err != nil || !slices.Contains(a.Plans, t.Plan) {
			continue
		}
		path, err := PlanConfigPath(base, t.Plan)
		if err != nil || checkSystemAgentPlanAccess(base, path) != nil {
			continue
		}
		c, err := readConfig(path)
		if err != nil {
			continue
		}
		l := catalog(base, t.Plan, c, a)
		if l == nil || l.Binding != t.Binding || !l.Valid(t.Rules, now) {
			continue
		}
		var prior fleet.Signed
		if privateRead(path+".timetable", &prior) == nil {
			prev, e := prior.Timetable(a.Signer, a.ID, now)
			if e == nil && (prev.Revision > t.Revision || prev.Revision == t.Revision && prev.Expires.After(now.Add(time.Hour))) {
				continue
			}
		}
		if err = privateWrite(path+".timetable", signed); err != nil {
			return err
		}
		notifyLive(path, nil)
	}
	if sig := answer.Immediate; sig != nil {
		x, e := sig.Start(a.Signer, a.ID, now)
		if e == nil && slices.Contains(a.Plans, x.Plan) {
			if path, err := PlanConfigPath(base, x.Plan); err == nil && checkSystemAgentPlanAccess(base, path) == nil {
				notifyLive(path, sig)
			}
		}
	}
	return nil
}

type claimReceipt struct {
	Agent, Nonce string
	ID           int64
	At           time.Time
}

func claimStart(base string, x fleet.Start, now time.Time) error {
	policyLock.Lock()
	defer policyLock.Unlock()
	var prev claimReceipt
	path := base + ".last-start"
	if err := privateRead(path, &prev); err != nil && !os.IsNotExist(err) {
		return errPolicy
	}
	if !x.Expires.After(now) || x.Issued.After(now) || prev.Agent == x.Agent && (prev.ID >= x.ID || prev.Nonce == x.Nonce || now.Sub(prev.At) < fleet.Cooldown) {
		return errPolicy
	}
	return privateWrite(path, claimReceipt{x.Agent, x.Nonce, x.ID, now})
}

type liveRunner struct {
	watchers map[string]chan struct{}
	cancel   context.CancelFunc
	revision int64
	binding  string
}

func (r *liveRunner) stop() {
	if r.cancel != nil {
		r.cancel()
	}
	*r = liveRunner{}
}
func (r *liveRunner) refresh(ctx context.Context, path string, c Config, l *fleet.LiveStatus, a connection, plan string, s *liveState, now time.Time, journal *runLog) {
	var sig fleet.Signed
	if !l.Schedules || privateRead(path+".timetable", &sig) != nil {
		r.stop()
		s.Revision = 0
		s.Clocks = nil
		return
	}
	t, e := sig.Timetable(a.Signer, a.ID, now)
	if e != nil || t.Plan != plan || t.Binding != l.Binding || t.Revision < s.Revision || !l.Valid(t.Rules, now) {
		r.stop()
		s.Clocks = nil
		return
	}
	s.Expires = t.Expires
	if r.revision == t.Revision && r.binding == l.Binding {
		return
	}
	r.stop()
	r.revision, r.binding = t.Revision, l.Binding
	watchCtx, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	r.watchers = map[string]chan struct{}{}
	clocks := map[string]ruleClock{}
	for _, rule := range t.Rules {
		clock, ok := s.Clocks[rule.Job]
		if !ok || clock.Rule != rule || s.Binding != l.Binding {
			next, _ := rule.Next(now.Add(fleet.MinInterval - time.Second))
			clock = ruleClock{Rule: rule, Next: next, Last: clock.Last}
		}
		clocks[rule.Job] = clock
		if !rule.Watch {
			continue
		}
		subset := c
		subset.WatchPaths = nil
		if rule.Job != "" {
			for i, j := range l.Jobs {
				if j.ID == rule.Job {
					subset.Jobs = c.Jobs[i : i+1 : i+1]
					break
				}
			}
		}
		changed := make(chan struct{}, 1)
		r.watchers[rule.Job] = changed
		go watchWithRecovery(watchCtx, subset, path, changed, journal, "", false)
	}
	s.Binding, s.Revision, s.Clocks = l.Binding, t.Revision, clocks
}
func (r *liveRunner) due(s *liveState, now time.Time) (string, string) {
	var target, origin string
	var first time.Time
	for id, clock := range s.Clocks {
		select {
		case <-r.watchers[id]:
			if clock.Dirty.IsZero() {
				clock.Dirty = now
				s.Clocks[id] = clock
			}
		default:
		}
		when, kind := clock.Next, "schedule"
		if !clock.Dirty.IsZero() && (when.IsZero() || clock.Dirty.Add(10*time.Second).Before(when)) {
			when, kind = clock.Dirty.Add(10*time.Second), "watch"
		}
		if when.IsZero() || now.Before(when) || now.Sub(clock.Last) < fleet.MinInterval {
			continue
		}
		if first.IsZero() || when.Before(first) {
			first, target, origin = when, id, kind
		}
	}
	return target, origin
}
func (r *liveRunner) poll(ctx context.Context, drain <-chan struct{}, slots chan struct{}, base, path string, c Config, state *daemonState, out, log io.Writer, journal *runLog) (bool, error) {
	a, e := readConnection(base)
	if e != nil {
		r.stop()
		return false, nil
	}
	var plan string
	for _, p := range a.Plans {
		if file, err := PlanConfigPath(base, p); err == nil && file == path {
			plan = p
			break
		}
	}
	if plan == "" || checkSystemAgentPlanAccess(base, path) != nil || c.BackupInterval == "off" || effectiveSchedule(path, c).BackupInterval == "off" {
		r.stop()
		return false, nil
	}
	if !a.ObserveOnly {
		if m, err := managed(path, c); err != nil || m.Agent != a.ID || m.Active.Backup == "off" {
			r.stop()
			return false, nil
		}
	}
	l := catalog(base, plan, c, a)
	if l == nil {
		r.stop()
		return false, nil
	}
	s := &state.Live
	if s.Agent != a.ID {
		*s = liveState{Agent: a.ID}
	}
	now := time.Now()
	r.refresh(ctx, path, c, l, a, plan, s, now, journal)
	job, origin := r.due(s, now)
	liveMail.Lock()
	sig, ok := liveMail.pending[path]
	delete(liveMail.pending, path)
	liveMail.Unlock()
	var x fleet.Start
	if ok {
		l.Ops = &fleet.Operations{Protection: controls(base, a).Protection}
		x, e = sig.Start(a.Signer, a.ID, now)
		if e == nil && x.Plan == plan && x.Binding == l.Binding && l.Immediate && x.Grant == l.Grant && l.AcceptsStart(x.Job, x.Jobs, x.Check, x.Hold) && x.ID > s.Request {
			origin, job = "immediate", x.Job
		}
	}
	if origin == "" {
		return false, nil
	}
	if slots != nil {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			return false, nil
		}
	}
	select {
	case <-drain:
		return false, nil
	case <-ctx.Done():
		return false, nil
	default:
	}
	actual, err := readConfig(path)
	if err != nil || binding(actual) != binding(c) || actual.PauseUntil.After(time.Now()) || actual.PauseOnBattery && onBattery(ctx) {
		return false, nil
	}
	current, e := readConnection(base)
	if e != nil || current.ID != a.ID || !slices.Contains(current.Plans, plan) {
		return false, nil
	}
	grant := controls(base, current)
	if origin == "immediate" {
		if grant.Grant == "" || (x.Hold && !grant.Protection) || catalog(base, plan, actual, current).Grant != x.Grant {
			return false, nil
		}
		if claimStart(base, x, time.Now()) != nil {
			return false, nil
		}
		s.Request, s.Result = x.ID, "running"
	} else {
		if !grant.Schedules {
			return false, nil
		}
		clock := s.Clocks[job]
		clock.Last, clock.Dirty = now, time.Time{}
		clock.Next, _ = clock.Rule.Next(now)
		s.Clocks[job] = clock
	}
	pick := liveSelection{Binding: binding(c)}
	if job != "" {
		for i, j := range l.Jobs {
			if j.ID == job {
				pick.Job = c.Jobs[i].Name
				break
			}
		}
		if pick.Job == "" {
			return false, errPolicy
		}
	}
	count := len(c.Jobs)
	var number int64
	if job != "" {
		count = 1
	}
	if origin == "immediate" {
		number = x.ID
		if len(x.Jobs) > 0 {
			pick.Jobs = map[string]bool{}
			for i, j := range l.Jobs {
				if slices.Contains(x.Jobs, j.ID) {
					pick.Jobs[c.Jobs[i].Name] = true
				}
			}
			if len(pick.Jobs) != len(x.Jobs) {
				return false, errPolicy
			}
			count = len(pick.Jobs)
			pick.Check, pick.Hold = x.Check, x.Hold
			job = "batch"
		}
	}
	state.beginReport(base, path, c, "backup", now, count, number)
	if r := state.ActiveRun; r != nil {
		if job == "batch" {
			r.Selected = slices.Clone(x.Jobs)
		} else if job != "" {
			r.Selected = []string{job}
		}
	}
	s.Started, s.Source, s.Origin = now, job, origin
	state.Running, state.BackupID, state.BackupProgress = "backup", "", nil
	if err = saveDaemonState(c.CacheDir, *state); err != nil {
		return false, err
	}
	task := context.WithValue(ctx, scheduledTaskKey{}, true)
	task = context.WithValue(task, liveSelectionKey{}, pick)
	task = observeDaemonBackup(task, c.CacheDir, state, journal)
	journal.info("Starting additional backup (%s).", origin)
	var captured time.Time
	task = context.WithValue(task, captureKey{}, &captured)
	err = Run(task, []string{"--config", path, "backup", "--all"}, out, log)
	finished := time.Now()
	rememberCycle(state, "backup", now, finished, err)
	event := &state.ConsoleEvents[len(state.ConsoleEvents)-1]
	event.Source, event.Origin = job, origin
	if origin == "immediate" {
		s.Result = event.Result
	}
	if job == "" && err == nil {
		state.complete(finished, captured)
	}
	s.Started, s.Source, s.Origin = time.Time{}, "", ""
	state.Running, state.BackupProgress = "", nil
	journal.info("Additional backup (%s): %s.", origin, event.Result)
	return true, saveDaemonState(c.CacheDir, *state)
}
