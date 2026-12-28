package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/maint"
)

type connection struct {
	fleet.Enrollment
	Server, Pin string
	Seed        []byte
	Plans       []string
	LastSync    time.Time
	// Older pilot identities retain the management rights granted at pairing.
	ObserveOnly bool `json:",omitempty"`
	askFolders  bool // Local pairing prompt only. Never serialized.
}

// Only pairing writes the private identity. A late reply cannot reconnect
// a locally unpaired machine or overwrite the key of a newer pairing.
type consoleReceipt struct {
	ID          string
	LastSync    time.Time
	Certificate []byte
}

func readConnection(base string) (connection, error) {
	var a connection
	if e := privateRead(base+".connection", &a); e != nil {
		return a, e
	}
	var rec consoleReceipt
	if privateRead(base+".connection-status", &rec) == nil && rec.ID == a.ID {
		a.LastSync = rec.LastSync
		if len(rec.Certificate) > 0 {
			a.Certificate = rec.Certificate
		}
	}
	return a, nil
}
func (a connection) serverURL() (*url.URL, error) {
	u, err := url.Parse(a.Server)
	if err != nil || !validEndpoint(a.Server, u, a.Pin) {
		return nil, errors.New("expected https://HOST:9444 and SHA-256 pin")
	}
	return u, nil
}

func (a connection) clientIdentity() (tls.Certificate, error) {
	key, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), a.Seed)
	if err != nil {
		return tls.Certificate{}, err
	}
	cert, err := x509.ParseCertificate(a.Certificate)
	if err != nil || !validClientIdentity(cert, a.ID, key, time.Now()) {
		return tls.Certificate{}, errPolicy
	}
	return tls.Certificate{Certificate: [][]byte{a.Certificate}, PrivateKey: key}, nil
}

func (a connection) exchange(ctx context.Context, enroll bool, in, out any) (bool, error) {
	u, e := a.serverURL()
	if e != nil {
		return false, e
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var identity []tls.Certificate
	if enroll {
		u.Host = net.JoinHostPort(u.Hostname(), "9445")
		u.Path = "/v1/enroll"
	} else {
		cert, err := a.clientIdentity()
		if err != nil {
			return false, err
		}
		identity = []tls.Certificate{cert}
		u.Path = "/v1/sync"
	}
	cfg, e := fleet.Pinned(ctx, u.Host, a.Pin)
	if e != nil {
		return false, e
	}
	cfg.Certificates = identity
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return errPolicy },
		Transport:     &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true, MaxResponseHeaderBytes: 16384},
	}
	endpoint := u.String()
	b, e := json.Marshal(in)
	if e != nil {
		return false, e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(b))
	if e != nil {
		return false, e
	}
	req.Header.Set("Content-Type", "application/json")
	budget, _ := ctx.Value(heartbeatKey{}).(*heartbeatBudget)
	if !enroll && budget != nil {
		if err := budget.reserve(time.Now()); err != nil {
			return false, err
		}
	}
	r, e := client.Do(req)
	if e != nil {
		return false, e
	}
	defer r.Body.Close()
	if !enroll && r.StatusCode == http.StatusTooManyRequests {
		return false, heartbeatDelay{rateDelay(r.Header.Get("Retry-After"), time.Now()), true}
	}
	if enroll && r.StatusCode == 202 {
		return false, nil
	}
	// An older console strictly rejects unknown fields. Retry the original
	// reporting protocol in stages without optional metadata and grants.
	if r.StatusCode == http.StatusBadRequest && !enroll {
		if report, ok := in.(fleet.Report); ok {
			for i, strip := range optionalCounters {
				if strip(&report) {
					if budget != nil {
						budget.trial |= 1 << i
					}
					return a.exchange(ctx, false, report, out)
				}
			}
		}
		if report, ok := in.(fleet.Report); ok && report.Update != nil && report.Update.Pending {
			u := *report.Update
			u.Pending = false
			report.Update = &u
			return a.exchange(ctx, false, report, out)
		}
		if report, ok := in.(fleet.Report); ok && stripCLIExtensions(&report) {
			return a.exchange(ctx, false, report, out)
		}
		if report, ok := in.(fleet.Report); ok && stripSourceDetails(&report) {
			return a.exchange(ctx, false, report, out)
		}
		if report, ok := in.(fleet.Report); ok && report.Explore != "" {
			report.Explore, report.Page = "", nil
			return a.exchange(ctx, false, report, out)
		}
		if report, ok := in.(fleet.Report); ok && stripSourceMetadata(&report) {
			return a.exchange(ctx, false, report, out)
		}
		if report, ok := in.(fleet.Report); ok && report.Update != nil {
			report.Update = nil
			return a.exchange(ctx, false, report, out)
		}
	}
	if r.StatusCode != 200 {
		if r.StatusCode == http.StatusForbidden {
			if enroll {
				return false, errors.New("console refused enrollment. Check network permissions and generate a fresh invitation")
			}
			return false, errors.New("console refused this agent. Check the network access rules and certificate revocation status")
		}
		return false, fmt.Errorf("console returned HTTP %d", r.StatusCode)
	}
	if err := fleet.Decode(r.Body, out); err != nil {
		return false, err
	}
	// Check an issued or renewed identity against the pinned authority
	// authenticating this response, before persisting or using it.
	var der []byte
	switch reply := out.(type) {
	case *fleet.Enrollment:
		der = reply.Certificate
	case *fleet.Answer:
		if len(reply.Certificate) == 0 {
			return true, nil
		}
		der = reply.Certificate
	default:
		return false, errPolicy
	}
	if r.TLS == nil || len(r.TLS.PeerCertificates) != 2 {
		return false, errPolicy
	}
	if err := verifyIssuedCertificate(der, r.TLS.PeerCertificates[1], a.Pin); err != nil {
		return false, err
	}
	return true, nil
}

func consoleCommand(ctx context.Context, base string, args []string, in io.Reader, out io.Writer) error {
	path := base + ".connection"
	if err := checkSystemAgentPlanAccess(base, ""); err != nil {
		return err
	}
	a, err := readConnection(base)
	if args[0] != "pair" {
		if errors.Is(err, os.ErrNotExist) {
			if args[0] == "connection" && len(args) == 1 {
				fmt.Fprintln(out, "console=unpaired")
				return nil
			}
			return errors.New("this agent is not connected. Run sovrel agent pair for this profile")
		}
		if err != nil {
			return err
		}
		if args[0] == "control" {
			return controlCommand(base, a, args[1:], out)
		}
		if args[0] == "connection" && len(args) == 2 && (args[1] == "--test" || args[1] == "--reconcile") {
			if args[1] == "--reconcile" {
				ctx = context.WithValue(ctx, reconcileRemoved{}, true)
			}
			if _, err = syncReport(ctx, base, a, false); err != nil {
				return fmt.Errorf("console connection test: %w", err)
			}
			if args[1] == "--reconcile" {
				fmt.Fprintln(out, "Confirmed retired plans reconciled. Active plans unchanged.")
			} else {
				fmt.Fprintln(out, "Authenticated. Status delivered. No changes applied.")
			}
			a, err = readConnection(base)
			if err != nil {
				return err
			}
		} else if len(args) != 1 {
			return errPolicy
		}
		if args[0] == "unpair" {
			if err = os.Remove(path); err != nil {
				return err
			}
			old := base + ".connection-status"
			for _, receipt := range slices.Compact([]string{systemRecord(old), old}) {
				if err = os.Remove(receipt); err != nil && !errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("disconnected, remove stale receipt: %w", err)
				}
			}
			fmt.Fprintln(out, "Disconnected. Active settings retained. Revoke the certificate in the console.")
			return nil
		}
		last := "never"
		if !a.LastSync.IsZero() {
			last = a.LastSync.Format(time.RFC3339)
		}
		fmt.Fprintf(out, "server=%s agent=%s last_sync=%s mode=%s\n", a.Server, a.ID, last, a.mode())
		if leaf, e := x509.ParseCertificate(a.Certificate); e == nil {
			fmt.Fprintf(out, "certificate_expires=%s\n", leaf.NotAfter.Format(time.RFC3339))
		}
		if args[0] == "permissions" {
			controls(base, a).describe(out)
			for _, name := range a.Plans {
				if a.ObserveOnly {
					fmt.Fprintf(out, "plan=%s no delegated plan edits\n", name)
					continue
				}
				p, e := PlanConfigPath(base, name)
				if e != nil {
					return e
				}
				var m managedPlan
				if e = privateRead(p+".console", &m); e != nil {
					return e
				}
				fmt.Fprintf(out, "plan=%s revision=%d status=%s backup=%s verify=%s\n", name, m.Revision, m.Status, m.Active.Backup, m.Active.Verify)
				fmt.Fprintf(out, "daily=%s folders=%q\n", m.Active.DailyTime, m.Active.Folders)
				if m.Status == "pending" {
					fmt.Fprintf(out, "proposed backup=%s daily=%s verify=%s folders=%q\n", m.Proposed.Backup, m.Proposed.DailyTime, m.Proposed.Verify, m.Proposed.Folders)
				}
				for _, event := range m.History {
					fmt.Fprintf(out, "%s revision=%d status=%s\n", event.At.Format(time.RFC3339), event.Revision, event.State)
				}
				for alias, root := range m.Roots {
					fmt.Fprintf(out, "%s = %s\n", alias, root.Path)
				}
			}
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return errors.New("already paired or unreadable connection; check agent connection")
	}
	reader := bufio.NewReader(in)
	invite, err := pairingInput(&a, args[1:], reader, in, out)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Console: %s\nAgent CA SHA-256: %s\nAccess: %s\n", a.Server, a.Pin, a.mode())
	fmt.Fprintln(out, "Check the address and fingerprint with your administrator before selecting plans. Shares device name, plan names and backup status.")
	if a.ObserveOnly {
		fmt.Fprintln(out, "Monitoring only. No remote controls will be granted.")
	} else {
		fmt.Fprintln(out, "Selected plans allow scheduling, immediate backups, restore tests and temporary protection. This device allows service discovery and signed updates on its local channel. Use agent pair --monitor for read-only access.")
	}
	plans, err := ListPlans(base)
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(reader)
	chosen := map[string]managedPlan{}
	for _, p := range plans {
		if err = checkSystemAgentPlanAccess(base, p.Config); err != nil {
			return err
		}
		c, ready, e := initializedAgentPlan(p.Config)
		if e != nil {
			return e
		}
		if !ready {
			continue
		}
		fmt.Fprintf(out, "Pair %s (%s)? [y/N] ", p.Name, p.Config)
		if !scanner.Scan() {
			return io.ErrUnexpectedEOF
		}
		if !slices.Contains([]string{"yes", "y", "o", "oui"}, strings.ToLower(strings.TrimSpace(scanner.Text()))) {
			continue
		}
		m := managedPlan{Base: base, Plan: p.Name, Binding: binding(c), Active: localSettings(c), Roots: map[string]allowedTree{}, Status: "local"}
		if a.ObserveOnly {
			a.Plans = append(a.Plans, p.Name)
			continue
		}
		if old, e := managed(p.Config, c); e == nil {
			m.Active = old.Active
			m.NotBefore = old.NotBefore
			m.IDs = old.IDs
			m.Roots = old.Roots
			if len(m.Roots) > 0 {
				fmt.Fprintf(out, "Previous permissions: %v. Keep for this console? [y/N] ", m.Roots)
				if !scanner.Scan() || !slices.Contains([]string{"yes", "y", "o", "oui"}, strings.ToLower(strings.TrimSpace(scanner.Text()))) {
					return errors.New("pairing cancelled to preserve existing folders")
				}
			}
		}
		for a.askFolders {
			fmt.Fprint(out, "Additional allowed directory as alias=/absolute/path, blank to finish: ")
			if !scanner.Scan() {
				return io.ErrUnexpectedEOF
			}
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				break
			}
			alias, path, ok := strings.Cut(line, "=")
			if !ok || !validPlanName(alias) || len(m.Roots) >= 128 || m.Roots[alias].Path != "" {
				return errPolicy
			}
			root, e := allowTree(p.Config, c, path)
			if e != nil {
				return fmt.Errorf("unsafe or overlapping root: %w", e)
			}
			m.Roots[alias] = root
		}
		a.Plans = append(a.Plans, p.Name)
		chosen[p.Config] = m
	}
	if len(a.Plans) == 0 || len(a.Plans) > 64 {
		return errors.New("select 1 to 64 initialized plans. Check sovrel plan list for this profile")
	}
	key, e := mldsa.GenerateKey(mldsa.MLDSA65())
	if e != nil {
		return e
	}
	a.Seed = key.Bytes()
	host, _ := os.Hostname()
	req := fleet.Request{Host: host, Platform: runtime.GOOS, Invite: invite}
	if e = req.Prove(key); e != nil {
		return e
	}
	fmt.Fprintf(out, "Confirm the same code in Sovrel Console: %s\n", req.Code())
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		ok, e := a.exchange(ctx, true, req, &a.Enrollment)
		if e != nil {
			return e
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if _, e = a.clientIdentity(); e != nil {
		return e
	}
	if _, e = mldsa.NewPublicKey(mldsa.MLDSA65(), a.Signer); e != nil {
		return e
	}
	if _, e = os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
		return errors.New("connection changed during pairing, check agent connection")
	}
	for p, m := range chosen {
		m.Agent = a.ID
		if e = publishPolicy(p, m, true); e != nil {
			return e
		}
	}
	// Persist fresh, identity-bound grants before publishing the identity to
	// the running supervisor. Never recreate them on load, upgrade or renewal.
	if e = privateWrite(base+".controls", pairingControls(a)); e != nil {
		return e
	}
	if e = privateWrite(path, a); e != nil {
		return e
	}
	fmt.Fprintln(out, "Paired. The running agent will sync automatically.")
	return nil
}

func collectStatus(base, path string, c Config, m managedPlan, a connection) (fleet.Status, error) {
	s, e := readDaemonState(c.CacheDir)
	if e != nil {
		return fleet.Status{}, e
	}
	s = s.withManualBackup(c.CacheDir)
	zone, _ := time.Now().Zone()
	p := fleet.Status{Name: m.Plan, Zone: zone, Settings: m.Active, LocalSources: len(c.Jobs), LastComplete: s.LastComplete, LastPartial: s.LastPartial, Next: s.Next, LastVerify: s.Verify.LastSuccess, Revision: m.Revision, State: m.Status, Task: s.Running, Events: s.ConsoleEvents}
	p.Inventory = consoleInventory(c)
	p.Inventory.Deferred = s.BackupDeferred != "" && m.Active.Backup != "off"
	for alias := range m.Roots {
		p.Roots = append(p.Roots, alias)
	}
	slices.Sort(p.Roots)
	// Never transmit full paths, job keys, credentials or raw errors.
	switch {
	case s.PID == 0:
		p.Issue = "stopped"
	case s.LastError != "":
		p.Issue = "failed"
	case s.Verify.LastError != "":
		p.Issue = "verification"
	case s.Prune.LastError != "":
		p.Issue = "maintenance"
	case ProtectionOverdue(time.Now(), m.Active.Backup, c.ProtectionMaxAge, s.LastComplete, s.ProtectionSince):
		p.Issue = "overdue"
	case m.Status == "rejected":
		p.Issue = "policy"
	case c.CleanupPaused:
		p.Issue = "hold"
	case s.LastPartial.After(s.completion()):
		p.Issue = "partial"
		p.Omission = s.Omission
	}
	if m.Status == "pending" && !m.Expires.After(time.Now()) {
		p.State = "rejected"
		p.Issue = "policy"
	}
	if _, _, e = m.sources(path, c, m.Active.Folders, m.IDs); e != nil {
		p.Issue = "source"
	}
	if b := s.BackupProgress; b != nil {
		p.BytesPerSecond = int64(b.Speed.At(time.Now()))
		p.Done = b.Done
		p.Total = b.Total
		p.Uploaded = b.Uploaded
	}
	// Use the same state (including manual backup results) for the phase,
	// omission counters and timestamps, even when a cycle changes mid-poll.
	liveReport(base, a, c, s, &p)
	mergeCLI(c.CacheDir, a.ID, &p)
	if g := controls(base, a); !a.ObserveOnly && g.Names {
		p.SourceNames = displaySources(p.Live, c.Jobs, g)
	}
	return p, nil
}
func syncConsole(ctx context.Context, base string, a connection) (bool, error) {
	return syncReport(ctx, base, a, true)
}

// Match the console's start guard. A ready CLI status reads committed
// headers without taking a repository lock. All tasks, including status,
// still prevent a console update via running and Report.CanUpdate.
func blocksImmediateBackup(p fleet.Status) bool {
	return p.Task != "" && !(p.Task == "status" && p.Live != nil && p.Live.Origin == "cli" && p.Live.Ready)
}

func syncReport(ctx context.Context, base string, a connection, apply bool) (bool, error) {
	host, _ := os.Hostname()
	report := fleet.Report{Host: host, Platform: runtime.GOOS, Version: Version}
	running := false
	var removed []string
	for _, name := range a.Plans {
		if removedConsolePlan(base, name) {
			report.Plans = append(report.Plans, fleet.Status{Name: name, Issue: "plan-removed"})
			removed = append(removed, name)
			continue
		}
		path, e := PlanConfigPath(base, name)
		if e != nil {
			return false, e
		}
		status := fleet.Status{Name: name, Issue: "local-change"}
		if checkSystemAgentPlanAccess(base, path) == nil {
			if c, e := readConfig(path); e == nil {
				if a.ObserveOnly {
					// Do not export paths or grants left by another pairing.
					m := managedPlan{Plan: name, Active: localSettings(effectiveSchedule(path, c)), Status: "local"}
					if p, e := collectStatus(base, path, c, m, a); e == nil {
						status = p
					}
				} else if m, e := managed(path, c); e == nil && m.Agent == a.ID {
					if p, e := collectStatus(base, path, c, m, a); e == nil {
						status = p
					}
				}
			}
		}
		if status.Task != "" {
			running = true
		}
		report.Plans = append(report.Plans, status)
	}
	if slots, _ := ctx.Value(updateSlots{}).(chan struct{}); apply && slots != nil {
		report.Update = updateStatus(base, a, len(slots) > 0 || slices.ContainsFunc(report.Plans, blocksImmediateBackup))
		if drainingUpdate(ctx) {
			report.Update.Busy, report.Update.Pending = true, true
			for i := range report.Plans {
				if l := report.Plans[i].Live; l != nil {
					l.Ready = false
				}
			}
		}
	}
	limitSourceMetadata(&report)
	boundConsoleReport(&report)
	if apply && !a.ObserveOnly && !drainingUpdate(ctx) {
		advertiseCatalog(base, a, &report)
	}
	var reply fleet.Answer
	budget, _ := ctx.Value(heartbeatKey{}).(*heartbeatBudget)
	if budget != nil {
		budget.prepare(&report, time.Now())
	}
	if _, e := a.exchange(ctx, false, report, &reply); e != nil {
		return false, e
	}
	if budget != nil {
		budget.accept(time.Now())
	}
	if len(reply.Certificate) > 0 {
		a.Certificate = reply.Certificate
		if _, e := a.clientIdentity(); e != nil {
			return false, e
		}
	}
	policyLock.Lock()
	defer policyLock.Unlock()
	current, err := readConnection(base)
	if err != nil || current.ID != a.ID || current.Server != a.Server || current.Pin != a.Pin || !bytes.Equal(current.Seed, a.Seed) || !bytes.Equal(current.Signer, a.Signer) || !slices.Equal(current.Plans, a.Plans) {
		return false, errPolicy
	}
	now := time.Now()
	// Heartbeats and certificate renewal continue, but accept no new work.
	if ctx.Value(reconcileRemoved{}) == true {
		if err := reconcileRemovedPlans(base, current, removed, reply.Retired); err != nil {
			return false, err
		}
	}
	apply = apply && !drainingUpdate(ctx)
	if apply {
		if reply.Inquiry != nil && !current.ObserveOnly && report.Explore != "" {
			queueCatalog(ctx, base, current, *reply.Inquiry)
		}
		if !running && reply.Immediate == nil && report.CanUpdate() {
			deliverUpdate(ctx, base, current, reply.Update)
		}
		if err := deliverLive(base, current, reply, now); err != nil {
			return false, err
		}
	}
	if !apply || a.ObserveOnly || current.ObserveOnly {
		reply.Policies = nil
	}
	for _, signed := range reply.Policies {
		p, e := signed.Open(a.Signer, a.ID, now)
		if e != nil || !slices.Contains(a.Plans, p.Plan) {
			continue
		}
		path, e := PlanConfigPath(base, p.Plan)
		if e != nil || checkSystemAgentPlanAccess(base, path) != nil {
			continue
		}
		c, e := readConfig(path)
		if e != nil {
			continue
		}
		m, e := managed(path, c)
		if e != nil || m.Agent != a.ID || p.Revision <= m.Revision {
			continue
		}
		if m.stage(path, c, p, now) == nil && m.Status == "pending" && slices.Equal(m.Active.Folders, p.Settings.Folders) {
			// A timing-only change must never repin a moved delegated directory.
			// Preserve the successful-cycle barrier for folder and verification changes.
			if m.BackupPending {
				m.Active.Backup, m.Active.DailyTime = p.Settings.Backup, p.Settings.DailyTime
				m.BackupPending = false
				m.NotBefore = now.Add(time.Hour)
				if st, e := readDaemonState(c.CacheDir); e == nil && !st.Next.IsZero() && st.Next.Before(m.NotBefore) {
					m.NotBefore = st.Next
				}
				if !m.VerifyPending {
					m.Status = "applied"
				}
			}
		}
		m.audit(now)
		if e = publishPolicy(path, m, false); e != nil {
			return false, e
		}
		notifyLive(path, nil)
	}
	// A concurrent status check must not roll back a renewed certificate.
	if len(reply.Certificate) == 0 {
		a.Certificate = current.Certificate
	}
	// Do not force a disk sync for every heartbeat.
	if len(reply.Certificate) == 0 && now.Sub(current.LastSync) >= 0 && now.Sub(current.LastSync) < 30*time.Second {
		return running, nil
	}
	a.LastSync = now
	return running, privateWrite(base+".connection-status", consoleReceipt{a.ID, now, a.Certificate})
}
func monitorConsole(ctx context.Context, base string, log io.Writer) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var next time.Time
	var identity string
	var retry time.Duration
	var budget heartbeatBudget
	throttled := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		a, e := readConnection(base)
		if e != nil {
			if !errors.Is(e, os.ErrNotExist) && identity != "!unreadable" {
				fmt.Fprintln(log, "Cannot read the Sovrel Console identity. Check agent connection and file permissions. Local scheduling continues.")
				identity = "!unreadable"
			}
			continue
		}
		if identity != a.ID {
			identity = a.ID
			budget = heartbeatBudget{}
			throttled = false
			next = time.Time{}
			retry = 0
		}
		if time.Now().Before(next) {
			continue
		}
		_, e = syncConsole(context.WithValue(ctx, heartbeatKey{}, &budget), base, a)
		var delay heartbeatDelay
		if errors.As(e, &delay) {
			if !throttled {
				fmt.Fprintf(log, "Sovrel Console: %s. Retrying in %s. Local scheduling continues.\n", delay.Error(), delay.wait)
			}
			throttled = true
			next = time.Now().Add(delay.wait)
			continue
		}
		if e != nil && ctx.Err() == nil {
			if retry == 0 {
				fmt.Fprintf(log, "Sovrel Console unavailable (%s). Local scheduling continues.\n", heartbeatReason(e))
			}
			retry = min(5*time.Minute, max(10*time.Second, 2*retry))
			next = time.Now().Add(retry)
			continue
		}
		if (retry > 0 || throttled) && e == nil {
			throttled = false
			fmt.Fprintln(log, "Sovrel Console reconnected.")
		}
		retry = 0
		next = time.Time{}
	}
}

func rememberCycle(s *daemonState, task string, started, finished time.Time, err error) {
	result := "complete"
	if err != nil {
		result = "failed"
		var partial PartialBackupError
		var restored maint.PartialRestoreError
		if errors.As(err, &partial) || errors.As(err, &restored) {
			result = "partial"
		}
	}
	ev := fleet.Event{Task: task, At: started.UTC(), DurationMS: finished.Sub(started).Milliseconds(), Result: result}
	if task == "backup" {
		ev.Uploaded = s.cycleUploaded
		ev.Points, ev.PointCount = s.cyclePoints, s.cyclePointCount
		var partial PartialBackupError
		if errors.As(err, &partial) {
			ev.Omission = partial.omission()
		}
	}
	if r := s.ActiveRun; r != nil {
		if err != nil && result == "failed" {
			r.Add(finished, faultCode(err), "", 0)
		}
		r.Add(finished, result, "", 0)
		ev.Trace = r
		ev.Source, ev.Origin = s.Live.Source, s.Live.Origin
		s.ActiveRun = nil
	}
	s.ConsoleEvents = append(s.ConsoleEvents, ev)
	s.trimConsoleRecords()
	if len(s.ConsoleEvents) > 16 {
		s.ConsoleEvents = s.ConsoleEvents[len(s.ConsoleEvents)-16:]
	}
}
