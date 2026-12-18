package app

import (
	"path/filepath"
	"sovrel.local/sovrel/internal/fleet"
	"strings"
	"testing"
	"time"
)

func TestLiveDurableReceipt(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	base := filepath.Join(dir, "profile")
	now := time.Now()
	x := fleet.Start{Agent: "agent", Nonce: "random", ID: 1, Issued: now, Expires: now.Add(time.Minute)}
	if e = claimStart(base, x, now); e != nil {
		t.Fatal(e)
	}
	if claimStart(base, x, now) == nil {
		t.Fatal("replay accepted")
	}
	x.ID++
	x.Nonce = "next"
	if claimStart(base, x, now.Add(time.Second)) == nil {
		t.Fatal("cooldown ignored")
	}
	x.Issued = now.Add(6 * time.Minute)
	x.Expires = x.Issued.Add(time.Minute)
	x.ID = 1
	if claimStart(base, x, x.Issued) == nil {
		t.Fatal("rollback accepted")
	}
	x.ID++
	if e = claimStart(base, x, x.Issued); e != nil {
		t.Fatal(e)
	}
}
func TestLiveDebounce(t *testing.T) {
	now := time.Now()
	changes := make(chan struct{}, 1)
	s := liveState{Clocks: map[string]ruleClock{"files": {Rule: fleet.Rule{Job: "files", Watch: true}}}}
	r := liveRunner{watchers: map[string]chan struct{}{"files": changes}}
	changes <- struct{}{}
	if _, k := r.due(&s, now); k != "" {
		t.Fatal("early watch")
	}
	changes <- struct{}{}
	if _, k := r.due(&s, now.Add(5*time.Second)); k != "" {
		t.Fatal("early watch")
	}
	if id, k := r.due(&s, now.Add(11*time.Second)); k != "watch" || id != "files" {
		t.Fatal("missed coalesced watch")
	}
	s.Clocks["files"] = ruleClock{Last: now, Next: now.Add(time.Minute)}
	if _, k := r.due(&s, now.Add(2*time.Minute)); k != "" {
		t.Fatal("rate limit")
	}
	if _, k := r.due(&s, now.Add(15*time.Minute)); k != "schedule" {
		t.Fatal("missed slot")
	}
}

func TestConsoleGrantLifecycle(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "config.yaml")
	a := connection{ID: "test-device", ObserveOnly: true}
	if g := controls(base, a); g.Schedules || g.Discovery || g.Protection || g.Grant != "" {
		t.Fatal("unexpected permission on a new monitoring profile")
	}
	var out strings.Builder
	if err := controlCommand(base, a, []string{"immediate", "on"}, &out); err != nil {
		t.Fatal(err)
	}
	g := controls(base, a)
	if g.Grant == "" || !strings.Contains(out.String(), "immediate=true") || strings.Contains(out.String(), g.Grant) || g.Schedules || g.Discovery || g.Protection {
		t.Fatal("grant is missing, disclosed or broader than requested")
	}
	if controls(base, connection{ID: "other-device", ObserveOnly: true}).Grant != "" {
		t.Fatal("grant crossed device identities")
	}
	out.Reset()
	if err := controlCommand(base, a, []string{"immediate", "off"}, &out); err != nil || controls(base, a).Grant != "" || !strings.Contains(out.String(), "immediate=false") {
		t.Fatal("grant not revoked")
	}
}

func TestConsolePairDefaultsAndRevocation(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "profile")
	a := connection{ID: "first"}
	g := pairingControls(a)
	if g.Agent != a.ID || !g.Schedules || !g.Protection || !g.Discovery || g.Grant == "" || g.Updates == "" || g.Updates == g.Grant || updateGrant(g, "off") != "" {
		t.Fatal("incomplete or overbroad grants")
	}
	if err := privateWrite(base+".controls", g); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := controlCommand(base, a, []string{"updates", "off"}, &out); err != nil {
		t.Fatal(err)
	}
	got := controls(base, a)
	if got.Updates != "" || got.Grant != g.Grant || !got.Discovery || !got.Protection || !got.Schedules {
		t.Fatal("lost individual choice")
	}
	if err := controlCommand(base, a, []string{"all", "off"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := controls(base, a); got != (localControls{Agent: a.ID}) {
		t.Fatal("grants recreated")
	}
	if err := controlCommand(base, a, []string{"all", "on"}, &out); err != nil {
		t.Fatal(err)
	}
	now := controls(base, a)
	if now.Updates == g.Updates || now.Grant == g.Grant || now.Grant == "" || now.Updates == "" || !now.Discovery || !now.Protection || !now.Schedules {
		t.Fatal("grants not rotated")
	}
	a.ObserveOnly = true
	if pairingControls(a) != (localControls{Agent: a.ID}) {
		t.Fatal("read-only pairing has controls")
	}
}
