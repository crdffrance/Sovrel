package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/update"
)

// The timer and an administrator request may wake two workers together.
// Serialize receipt consumption, not backups. The installation gate still
// has to be acquired immediately before publishing either executable.
func acquireWorker(base string) (*os.File, error) {
	path, err := privateTarget(base + ".last-update")
	if err != nil {
		return nil, err
	}
	f, err := openOperationLock(filepath.Dir(path), "scheduled-update.lock", 0600)
	if err != nil {
		return nil, err
	}
	if err = filelock.Lock(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// A separate optional record keeps the anti-replay receipt readable by
// earlier releases. Do not send local error strings or filenames.
type updateDiagnostic struct {
	Agent, Nonce, Code string
	ID                 int64
}

func diagnosticPath(base string) string { return systemRecord(base+".last-update") + ".diagnostic" }
func rememberFailure(base string, r updateReceipt, code string) error {
	if code != "" {
		_ = privateWrite(diagnosticPath(base), updateDiagnostic{r.Agent, r.Nonce, code, r.ID})
	}
	return privateWrite(base+".last-update", r)
}

func lastUpdateCause(base string, r updateReceipt, state string) string {
	if state != "failed" && state != "refused" {
		return ""
	}
	if r.State == "restarting" {
		return "restart"
	}
	if r.State == "requested" || r.State == "running" {
		return "timeout"
	}
	var d updateDiagnostic
	if privateRead(diagnosticPath(base), &d) == nil && d.Agent == r.Agent && d.ID == r.ID && d.Nonce == r.Nonce && fleet.ValidUpdateCause(d.Code) {
		return d.Code
	}
	return ""
}

func workerFailure(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, filelock.ErrBusy):
		return "busy"
	case errors.Is(err, errPolicy):
		return "policy"
	case errors.Is(err, update.ErrRateLimit):
		return "limit"
	case errors.Is(err, update.ErrVerification):
		return "verification"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	case errors.Is(err, update.ErrReleaseNetwork):
		return "network"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	}
	switch c := faultCode(err); c {
	case "certificate", "space", "quota", "readonly", "dns", "network", "timeout":
		return c
	}
	return ""
}

// In a systemd installation, a managed .path unit can wake an isolated
// service on receipt publication. Only the worker validates and consumes
// a signed request. Older installations still use the fixed systemctl call.
func waitForPickup(ctx context.Context, base string, r updateReceipt, d time.Duration) bool {
	timeout := time.NewTimer(d)
	defer timeout.Stop()
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()
	for {
		var last updateReceipt
		if privateRead(base+".last-update", &last) == nil && (last.Nonce != r.Nonce || last.State != "requested") {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-timeout.C:
			return false
		case <-poll.C:
		}
	}
}

func waitForResult(ctx context.Context, base string, r updateReceipt) {
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	for {
		var last updateReceipt
		if privateRead(base+".last-update", &last) != nil || last.Nonce != r.Nonce || last.State != "running" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		}
	}
}
