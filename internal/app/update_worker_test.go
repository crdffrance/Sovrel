package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/update"
	"testing"
	"time"
)

func TestUpdateWorkerCoordination(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	base := filepath.Join(dir, "config.yaml")
	f, e := acquireWorker(base)
	if e != nil {
		t.Fatal(e)
	}
	if another, e := acquireWorker(base); !errors.Is(e, filelock.ErrBusy) {
		if another != nil {
			another.Close()
		}
		t.Fatalf("concurrent worker admitted %v", e)
	}
	f.Close()
	f, e = acquireWorker(base)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	// The download lock must not block backup leases.
	gate, e := lockOperation(base, "", false)
	if e != nil {
		t.Fatal(e)
	}
	defer gate.Close()
	if _, e := lockOperation(base, "", true); !errors.Is(e, filelock.ErrBusy) {
		t.Fatal(e)
	}
}

func TestUpdateHandoffAndFailureScope(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	base := filepath.Join(dir, "config.yaml")
	rec := updateReceipt{claimReceipt: claimReceipt{"agent", "A", 3, time.Now()}, State: "requested"}
	if e = privateWrite(base+".last-update", rec); e != nil {
		t.Fatal(e)
	}
	if waitForPickup(t.Context(), base, rec, time.Millisecond) {
		t.Fatal("unconfirmed pickup")
	}
	rec.State = "failed"
	if e = rememberFailure(base, rec, "network"); e != nil {
		t.Fatal(e)
	}
	if !waitForPickup(t.Context(), base, rec, time.Second) || lastUpdateCause(base, rec, "failed") != "network" {
		t.Fatal("missing failure")
	}
	rec.Nonce = "B"
	if lastUpdateCause(base, rec, "failed") != "" {
		t.Fatal("inherited failure")
	}
	rec.State = "restarting"
	if lastUpdateCause(base, rec, "failed") != "restart" || lastUpdateCause(base, rec, "updated") != "" {
		t.Fatal("restart state")
	}
}
func TestUpdateCauseBoundedAndOptional(t *testing.T) {
	for e, code := range map[error]string{update.ErrReleaseNetwork: "network", context.DeadlineExceeded: "timeout", os.ErrPermission: "permission", errPolicy: "policy", filelock.ErrBusy: "busy", update.ErrRateLimit: "limit", update.ErrVerification: "verification"} {
		if workerFailure(e) != code {
			t.Fatal(e)
		}
		u := &fleet.UpdateStatus{Policy: "stable", Request: 1, Result: "failed", Cause: code}
		if !u.Valid() {
			t.Fatal(code)
		}
		r := fleet.Report{Update: u}
		if !stripPerformance(&r) || r.Update.Cause != "" || u.Cause != code || r.Update.Request != 1 || r.Update.Result != "failed" {
			t.Fatal("legacy fallback")
		}
		u.Result = "current"
		if u.Valid() {
			t.Fatal("success with error")
		}
		u.Result = "failed"
		u.Cause = "free text"
		if u.Valid() {
			t.Fatal("unbounded diagnostic")
		}
	}
}
