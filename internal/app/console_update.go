package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/update"
)

// The supervisor alone can dispatch an update. A pairing, a connection test
// and an interactive sync cannot claim requests.
type updateSlots struct{}
type updateDrain struct{}

func drainingUpdate(ctx context.Context) bool {
	drain, _ := ctx.Value(updateDrain{}).(<-chan struct{})
	select {
	case <-drain:
		return true
	default:
		return false
	}
}

const updateTimeout = 20 * time.Minute

type updateReceipt struct {
	claimReceipt
	Signed        fleet.Signed
	State, Target string
}

func updateGrant(g localControls, policy string) string {
	if g.Updates == "" || (policy != "stable" && policy != "preview") {
		return ""
	}
	return fleet.Hash([]byte(g.Updates + "\x00" + Version + "\x00" + policy))[:32]
}

func updatePolicy(base string) string {
	layout, err := installedSetupLayout()
	if err != nil || layout.config != base {
		return "unsupported"
	}
	policy, err := update.AgentPolicy(Version)
	if err != nil {
		return "invalid"
	}
	if policy == "off" {
		return policy
	}
	if policy == "" {
		return "missing"
	}
	if runtime.GOOS == "linux" && base != dsmConfig {
		if info, err := os.Lstat("/etc/systemd/system/sovrel-update.service"); err != nil || !info.Mode().IsRegular() {
			return "missing"
		}
	}
	return policy
}

func (r updateReceipt) status(now time.Time) (string, bool) {
	switch r.State {
	case "restarting":
		if r.Target != "" && strings.TrimPrefix(Version, "v") == strings.TrimPrefix(r.Target, "v") {
			return "updated", false
		}
		fallthrough
	case "requested", "running":
		if now.Sub(r.At) < updateTimeout {
			return r.State, true
		}
		return "failed", false
	}
	return r.State, false
}

// Keep the private profile lock for existing installations.
func profileGate(base string, exclusive bool) (*os.File, error) {
	dir := filepath.Dir(systemRecord(base + ".last-update"))
	if err := privatefile.CheckRootPathForWrite(dir); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	f, err := openOperationLock(dir, "agent-operations.lock", 0600)
	if err != nil {
		return nil, err
	}
	if exclusive {
		err = filelock.Lock(f)
	} else {
		err = filelock.ProbeShared(f)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

type operationLease struct {
	profile, installation *os.File
}

func (l *operationLease) Close() {
	if l.installation != nil {
		l.installation.Close()
	}
	if l.profile != nil {
		l.profile.Close()
	}
}

// A Unix desktop agent uses a different profile from the privileged updater.
// Coordinate through the installed CLI, which the updater publishes last.
// Root never reads or writes a user's profile to discover active operations.
func operationGate(base string, exclusive bool) (*operationLease, error) {
	var cli string
	if runtime.GOOS != "windows" && (exclusive || os.Geteuid() != 0 || base == "") {
		self, err := os.Executable()
		t, e := update.InstalledDesktopTargets()
		if err == nil && e == nil && (self == t.CLI || self == t.GUI || runtime.GOOS == "darwin" && self == "/usr/local/bin/sovrel") {
			cli = t.CLI
		}
	}
	return lockOperation(base, cli, exclusive)
}

func lockOperation(base, cli string, exclusive bool) (*operationLease, error) {
	if base == "" && cli == "" {
		return nil, nil
	}
	var l operationLease
	var err error
	if base != "" {
		l.profile, err = profileGate(base, exclusive)
		if err != nil {
			return nil, err
		}
	}
	if cli != "" {
		l.installation, err = executableGate(cli, exclusive)
		if err != nil && (exclusive || !os.IsNotExist(err)) {
			l.Close()
			return nil, err
		}
	}
	return &l, nil
}

func operationActive(base string) bool {
	f, err := operationGate(base, true)
	if err != nil {
		return true
	}
	f.Close()
	return false
}

func usesProfileGate(base, config string) bool {
	parent := filepath.Dir(filepath.Dir(config))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(config, base) || strings.EqualFold(parent, plansRoot(base))
	}
	return config == base || parent == plansRoot(base)
}

func beginPlanOperation(ctx context.Context, config string) (*operationLease, error) {
	var base string
	l, e := installedSetupLayout()
	config, absErr := filepath.Abs(config)
	if e == nil && absErr == nil && usesProfileGate(l.config, config) {
		base = l.config
	}
	// The operation can outlive enrollment. Take the lock even before pairing.
	for {
		f, err := operationGate(base, false)
		if !errors.Is(err, filelock.ErrBusy) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func updateStatus(base string, a connection, busy bool) *fleet.UpdateStatus {
	policy := updatePolicy(base)
	u := &fleet.UpdateStatus{Policy: policy, Busy: busy, Grant: updateGrant(controls(base, a), policy)}
	if u.Grant != "" && !busy {
		u.Busy = operationActive(base) || !updateIdle(base)

	}
	var prev updateReceipt
	if err := privateRead(base+".last-update", &prev); err == nil && prev.Agent == a.ID {
		state, active := prev.status(time.Now())
		u.Cause = lastUpdateCause(base, prev, state)
		u.Request, u.Result, u.Busy = prev.ID, state, u.Busy || active
		if !u.Valid() {
			return &fleet.UpdateStatus{Policy: "invalid"}
		}
	} else if err != nil && !os.IsNotExist(err) {
		return &fleet.UpdateStatus{Policy: "invalid"}
	}
	return u
}

// Called under policyLock. Persist the high water mark before handing off to
// the OS. An old request can never be reissued by a heartbeat or a restart.
func claimUpdate(base string, a connection, sig fleet.Signed, policy string, now time.Time) (updateReceipt, error) {
	x, err := sig.Update(a.Signer, a.ID, updateGrant(controls(base, a), policy), now)
	if err != nil {
		return updateReceipt{}, errPolicy
	}
	var prev updateReceipt
	path := base + ".last-update"
	if err = privateRead(path, &prev); err != nil && !os.IsNotExist(err) {
		return updateReceipt{}, errPolicy
	}
	if _, busy := prev.status(now); prev.Agent == a.ID && (busy || prev.ID >= x.ID || prev.Nonce == x.Nonce || now.Sub(prev.At) < fleet.Cooldown) {
		return updateReceipt{}, errPolicy
	}
	r := updateReceipt{claimReceipt: claimReceipt{x.Agent, x.Nonce, x.ID, now}, Signed: sig, State: "requested"}
	return r, privateWrite(path, r)
}

func deliverUpdate(ctx context.Context, base string, a connection, sig *fleet.Signed) {
	slots, _ := ctx.Value(updateSlots{}).(chan struct{})
	if drainingUpdate(ctx) || slots == nil || sig == nil || ctx.Err() != nil || operationActive(base) {
		return
	}
	// Reserve the scheduler slot until the OS updater returns.
	select {
	case slots <- struct{}{}:
	default:
		return
	}
	// Do not consume a signed request while the timer is already checking.
	// The next heartbeat can redeliver the same authorization until expiry.
	gate, err := acquireWorker(base)
	if err != nil {
		<-slots
		return
	}
	rec, err := claimUpdate(base, a, *sig, updatePolicy(base), time.Now())
	gate.Close()
	if err != nil {
		<-slots
		return
	}
	go func() {
		defer func() { <-slots }()
		// Always use the installed service for systemd, including with a read-only
		// /usr in the daemon. No shell, sudo, arbitrary arguments or service restart.
		ctx, cancel := context.WithTimeout(context.Background(), updateTimeout)
		defer cancel()
		var launchErr error
		if runtime.GOOS == "linux" && base != dsmConfig {
			// Wait briefly for a path-activated worker before using the legacy
			// service. The monitor continues to publish heartbeats meanwhile.
			unit := "sovrel-update.service"
			if fi, e := os.Lstat("/etc/systemd/system/sovrel-update-request.path"); e == nil && fi.Mode().IsRegular() {
				unit = "sovrel-update-request.service"
				if waitForPickup(ctx, base, rec, 4*time.Second) {
					waitForResult(ctx, base, rec)
					return
				}
			}
			launchErr = exec.CommandContext(ctx, "/usr/bin/systemctl", "--no-ask-password", "start", unit).Run()
		} else if cli, e := os.Executable(); e == nil {
			launchErr = exec.CommandContext(ctx, cli, "update", "--requested").Run()
		} else {
			launchErr = e
		}
		// A simultaneous timer or second OS worker may already be handling it.
		if waitForPickup(ctx, base, rec, 2*time.Second) {
			waitForResult(ctx, base, rec)
			return
		}
		policyLock.Lock()
		defer policyLock.Unlock()
		worker, e := acquireWorker(base)
		if e != nil {
			return
		}
		defer worker.Close()
		var last updateReceipt
		if privateRead(base+".last-update", &last) == nil && last.Nonce == rec.Nonce && last.State == "requested" {
			code := "service"
			if errors.Is(launchErr, os.ErrPermission) {
				code = "permission"
			}
			last.State = "failed"
			_ = rememberFailure(base, last, code)
		}
	}()
}

// Recheck every local plan, including plans not shared with the console.
// The supervisor also drains active operations on binary replacement.
func updateIdle(base string) bool {
	plans, err := ListPlans(base)
	if err != nil {
		return false
	}
	for _, p := range plans {
		if checkSystemAgentPlanAccess(base, p.Config) != nil {
			return false
		}
		c, err := readConfig(p.Config)
		if err != nil {
			return false
		}
		st, err := readDaemonState(c.CacheDir)
		if err != nil || st.Running != "" {
			return false
		}
	}
	return true
}

// Downloads do not hold the gate. Check again under the exclusive lock
// just before replacing either executable, including on an unpaired timer.
func idleUpdateGate(base string) (*operationLease, error) {
	f, err := operationGate(base, true)
	if err != nil {
		return nil, err
	}
	if !updateIdle(base) {
		f.Close()
		return nil, filelock.ErrBusy
	}
	return f, nil
}

func runScheduledWorker(ctx context.Context, out io.Writer, requestOnly bool) error {
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	base := layout.config
	worker, err := acquireWorker(base)
	if requestOnly && errors.Is(err, filelock.ErrBusy) {
		// The .path unit can wake before the publisher releases the receipt lock.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
		worker, err = acquireWorker(base)
	}
	if errors.Is(err, filelock.ErrBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer worker.Close()
	path := base + ".last-update"
	var rec updateReceipt
	if err = privateRead(path, &rec); err != nil && !os.IsNotExist(err) {
		return err
	}
	pending := rec.State == "requested" && time.Since(rec.At) < updateTimeout
	if requestOnly && !pending {
		return nil
	}
	a, err := readConnection(base)
	unpaired := os.IsNotExist(err) && !pending
	if err != nil && !unpaired {
		return err
	}
	if !pending {
		if _, active := rec.status(time.Now()); active || !updateIdle(base) || operationActive(base) {
			return nil
		}
		// Local timers remain independent of the remote grant. Both entry
		// points require a signed, newer build with console support.
		var gate *operationLease
		defer func() {
			if gate != nil {
				gate.Close()
			}
		}()
		_, err = update.RunPairedAutomatic(ctx, Version, out, func() error {
			var lockErr error
			gate, lockErr = idleUpdateGate(base)
			return lockErr
		})
		if errors.Is(err, filelock.ErrBusy) {
			return nil
		}
		return err
	}
	grant := updateGrant(controls(base, a), updatePolicy(base))
	x, err := rec.Signed.Update(a.Signer, a.ID, grant, time.Now())
	if err != nil || rec.Agent != a.ID || rec.ID != x.ID || rec.Nonce != x.Nonce {
		rec.State = "refused"
		return errors.Join(errPolicy, rememberFailure(base, rec, "policy"))
	}
	if operationActive(base) || !updateIdle(base) {
		rec.State = "refused"
		return rememberFailure(base, rec, "busy")
	}
	rec.State = "running"
	if err = privateWrite(path, rec); err != nil {
		return err
	}
	var gate *operationLease
	defer func() {
		if gate != nil {
			gate.Close()
		}
	}()
	check := func() error {
		current, e := readConnection(base)
		var last updateReceipt
		if e != nil || current.ID != a.ID || !bytes.Equal(current.Signer, a.Signer) || updateGrant(controls(base, current), updatePolicy(base)) != grant ||
			privateRead(path, &last) != nil || last.Agent != rec.Agent || last.ID != rec.ID || last.Nonce != rec.Nonce || last.State != "running" {
			return errPolicy
		}
		return nil
	}
	rec.Target, err = update.RunPairedAutomatic(ctx, Version, out, func() error {
		if err := check(); err != nil {
			return err
		}
		var e error
		gate, e = idleUpdateGate(base)
		return e
	})
	switch {
	case errors.Is(err, errPolicy), errors.Is(err, filelock.ErrBusy):
		rec.State = "refused"
	case errors.Is(err, update.ErrAgentIncompatible):
		rec.State = "incompatible"
	case err != nil:
		rec.State = "failed"
	case rec.Target == "" && check() != nil:
		err = errPolicy
		rec.State = "refused"
	case rec.Target == "":
		rec.State = "current"
	default:
		rec.State = "restarting"
	}
	return errors.Join(err, rememberFailure(base, rec, workerFailure(err)))
}
