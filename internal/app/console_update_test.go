package app

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/update"
)

func TestConsoleUpdateGrantAndReceipt(t *testing.T) {
	key, e := mldsa.GenerateKey(mldsa.MLDSA65())
	if e != nil {
		t.Fatal(e)
	}
	a := connection{Enrollment: fleet.Enrollment{ID: "one", Signer: key.PublicKey().Bytes()}, ObserveOnly: true}
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	base := filepath.Join(dir, "config.yaml")
	if updateGrant(controls(base, a), "stable") != "" {
		t.Fatal("new grant enabled by default")
	}
	toggle := func(v string) string {
		t.Helper()
		if e := controlCommand(base, a, []string{"updates", v}, io.Discard); e != nil {
			t.Fatal(e)
		}
		g := controls(base, a)
		if g.Schedules || g.Grant != "" || g.Protection || g.Discovery || updateGrant(g, "off") != "" || updateGrant(g, "") != "" {
			t.Fatal("other permissions changed")
		}
		return updateGrant(g, "stable")
	}
	at := time.Now()
	x := fleet.UpdateRequest{Agent: "one", Grant: toggle("on"), ID: 4, Nonce: rand.Text(), Issued: at, Expires: at.Add(time.Minute)}
	sig, _ := x.Sign(key)
	if _, err := claimUpdate(base, a, sig, "preview", at); err == nil {
		t.Fatal("channel changed")
	}
	if toggle("off") != "" {
		t.Fatal("revocation failed")
	}
	if _, err := claimUpdate(base, a, sig, "stable", at); err == nil {
		t.Fatal("revoked grant accepted")
	}
	fresh := toggle("on")
	if fresh == x.Grant || fresh == "" {
		t.Fatal("grant did not rotate")
	}
	if _, err := claimUpdate(base, a, sig, "stable", at); err == nil {
		t.Fatal("old authorization accepted")
	}
	x.Grant = fresh
	sig, _ = x.Sign(key)
	rec, err := claimUpdate(base, a, sig, "stable", at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = claimUpdate(base, a, sig, "stable", at); err == nil {
		t.Fatal("request replayed")
	}
	rec.State, rec.Target = "restarting", "v9.9.9"
	if state, busy := rec.status(at); state != "restarting" || !busy {
		t.Fatal("confirmed before restart")
	}
	rec.Target = Version
	if state, busy := rec.status(at); state != "updated" || busy {
		t.Fatal("missing confirmation")
	}
	if updateStatus(base, a, false).Policy != "unsupported" {
		t.Fatal("custom profile allowed")
	}
	var out bytes.Buffer
	if e := Run(t.Context(), []string{"--console-protocol"}, &out, io.Discard); e != nil || out.String() != update.AgentProtocol+"\n" {
		t.Fatal("agent protocol probe", e)
	}
}

func TestConsoleUpdateGate(t *testing.T) {
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	base := filepath.Join(dir, "config.yaml")
	if operationActive(base) {
		t.Fatal("idle")
	}
	for _, op := range []string{"backup", "restore"} {
		f, e := operationGate(base, false)
		if e != nil {
			t.Fatal(e)
		}
		if !operationActive(base) {
			t.Fatal("installation allowed during", op)
		}
		f.Close()
	}
	f, e := operationGate(base, true)
	if e != nil {
		t.Fatal(e)
	}
	if g, e := operationGate(base, false); e == nil {
		g.Close()
		t.Fatal("overlapping operation")
	}
	f.Close()
	if operationActive(base) {
		t.Fatal("lock leaked")
	}
	if state, _ := (updateReceipt{Target: "v" + strings.TrimPrefix(Version, "v"), State: "restarting"}).status(time.Now()); state != "updated" {
		t.Fatal("tag prefix mismatch")
	}
}
