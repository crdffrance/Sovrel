package app

import (
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/fleet"
)

func TestConsoleContinuity(t *testing.T) {
	ctx, base, c := manualFixture(t)
	a, err := readConnection(base)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(base + ".connection"); err != nil {
		t.Fatal(err)
	}
	key := func() *mldsa.PrivateKey {
		k, e := mldsa.GenerateKey(mldsa.MLDSA65())
		if e != nil {
			t.Fatal(e)
		}
		return k
	}
	rootKey, serverKey := key(), key()
	clientKey, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), a.Seed)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "QA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	issue := func(cert *x509.Certificate, k *mldsa.PrivateKey) []byte {
		b, e := x509.CreateCertificate(rand.Reader, cert, ca, k.Public(), rootKey)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	der := issue(ca, rootKey)
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter}
	serverCert := issue(leaf, serverKey)
	leaf.SerialNumber = big.NewInt(3)
	leaf.Subject.CommonName = a.ID
	leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	a.Certificate = issue(leaf, clientKey)
	a.Server = "https://127.0.0.1:9444"
	a.Pin = fleet.Hash(der)
	var tries atomic.Int32
	received := make(chan fleet.TerminalBatch, 8)
	reports := make(chan fleet.Report, 4)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.VerifiedChains) == 0 || fleet.Peer(*r.TLS) != nil {
			t.Error("unauthenticated")
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/v1/terminal":
			var b fleet.TerminalBatch
			if json.NewDecoder(r.Body).Decode(&b) != nil || !b.Valid(time.Now()) {
				t.Error("bad batch")
				w.WriteHeader(400)
				return
			}
			received <- b
			if tries.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
		case "/v1/sync":
			var p fleet.Report
			if json.NewDecoder(r.Body).Decode(&p) != nil {
				t.Error("report")
			}
			reports <- p
			if len(p.Plans) == 1 && p.Plans[0].Name == "legacy" && p.Plans[0].Live.Ops.FileMetrics != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			io.WriteString(w, "{}")
		default:
			w.WriteHeader(404)
		}
	}))
	srv.Listener.Close()
	srv.Listener, err = net.Listen("tcp4", "127.0.0.1:9444")
	if err != nil {
		t.Skip("console loopback port unavailable", err)
	}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = fleet.TLS()
	srv.TLS.ClientAuth = tls.RequireAndVerifyClientCert
	srv.TLS.ClientCAs = x509.NewCertPool()
	srv.TLS.ClientCAs.AddCert(ca)
	srv.TLS.Certificates = []tls.Certificate{{Certificate: [][]byte{serverCert, der}, PrivateKey: serverKey}}
	srv.StartTLS()
	defer srv.Close()
	// An authenticated older console rejects unknown JSON fields. Only the
	// new file counters should be dropped, with the original identity,
	// estimate and update barrier intact.
	old := fleet.Report{Plans: []fleet.Status{{Name: "legacy", Task: "backup", Live: &fleet.LiveStatus{Phase: string(PhaseBackup), Ops: &fleet.Operations{
		FileMetrics: &fleet.FileMetrics{CacheHitFiles: 14}, Forecast: &fleet.Forecast{Done: 7, Total: 14}, MySQLProcesses: 2,
	}}}}, Update: &fleet.UpdateStatus{Busy: true, Pending: true}}
	if ok, e := a.exchange(ctx, false, old, &fleet.Answer{}); !ok || e != nil {
		t.Fatal("legacy retry failed", e)
	}
	original, retried := <-reports, <-reports
	if original.Plans[0].Live.Ops.FileMetrics.CacheHitFiles != 14 || retried.Plans[0].Live.Ops.FileMetrics != nil ||
		retried.Plans[0].Live.Ops.MySQLProcesses != 2 || retried.Plans[0].Live.Ops.Forecast.Done != 7 || !retried.Update.Pending {
		t.Fatal("legacy retry discarded unrelated fields")
	}
	journal := newRunLog(io.Discard)
	run, o := startCLIReport(ctx, base, base, c, "backup", c.Jobs, journal)
	if o == nil {
		t.Fatal("no watcher")
	}
	finish := sync.OnceFunc(func() { o.finish(nil) })
	defer finish()
	journal.info("Checking repository access and backup lock...")
	if len(o.feed.queue) != 0 {
		t.Fatal("pre-enrollment line retained")
	}
	if err = privateWrite(base+".connection", a); err != nil {
		t.Fatal(err)
	}
	next := func() fleet.TerminalBatch {
		select {
		case b := <-received:
			return b
		case <-time.After(8 * time.Second):
			t.Fatal("no delivery")
			return fleet.TerminalBatch{}
		}
	}
	first := next()
	reportOperation(run, OperationProgress{Job: "confidential", Phase: PhaseBackup, Done: 75, Total: 100})
	journal.info("Preparing cache and backing up %s...", "confidential")
	retry := next()
	if !retry.Run.Equal(first.Run) || len(retry.Lines) < 2 || retry.Lines[0].Seq != first.Lines[0].Seq || retry.Lines[1].Code != "prepare" || strings.Contains(retry.Lines[1].Render(), "confidential") {
		t.Fatal("retry lost, reordered or disclosed lines", retry)
	}
	if p := manualProjection(c, a.ID); p.Done != 75 || p.Task != "backup" || !p.Live.Ops.Run.At.Equal(first.Run) {
		t.Fatal("missing run", p)
	}
	slots := make(chan struct{}, 1)
	slots <- struct{}{}
	drain := make(chan struct{})
	close(drain)
	drainCtx := context.WithValue(context.WithValue(ctx, updateSlots{}, slots), updateDrain{}, (<-chan struct{})(drain))
	for range 2 {
		if _, err = syncConsole(drainCtx, base, a); err != nil {
			t.Fatal(err)
		}
		r := <-reports
		if r.Update == nil || !r.Update.Pending || !r.Update.Busy || !r.Update.Valid() || r.CanUpdate() {
			t.Fatal("unsafe drain", r.Update)
		}
	}
	finish()

	// A status-only heartbeat must not tell the console to reject a backup.
	// Keep the update barrier when a real slot is occupied.
	a.ObserveOnly = true
	if err := privateWrite(base+".connection", a); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf("host: example\nrepository: {local_path: %q}\ncache_dir: %q\nbackups: [{name: confidential, path: %q}]\n", base+".repo", c.CacheDir, c.Jobs[0].Path)
	if err := writePrivateFixture(base, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveDaemonState(c.CacheDir, daemonState{PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	_, status := startCLIReport(ctx, base, base, c, "status", nil, newRunLog(io.Discard))
	if status == nil {
		t.Fatal("no status observer")
	}
	defer status.finish(nil)
	for _, busy := range []bool{true, false} {
		if !busy {
			<-slots
		}
		active, err := syncConsole(context.WithValue(ctx, updateSlots{}, slots), base, a)
		if err != nil {
			t.Fatal(err)
		}
		r := <-reports
		if !active || r.Update == nil || r.Update.Busy != busy || r.CanUpdate() || len(r.Plans) != 1 || r.Plans[0].Task != "status" || r.Plans[0].Live == nil || !r.Plans[0].Live.Ready {
			t.Fatalf("incorrect status heartbeat, expected busy=%v: %+v %+v", busy, r.Update, r.Plans)
		}
	}
	// Use a fresh managed profile and the same authenticated loopback transport.
	// Check the wire report, including both the live CLI and the committed event.
	t.Run("added-folder", func(t *testing.T) {
		path, _, _ := folderFixture(t, "default")
		paired := a
		paired.ObserveOnly = false
		if err := privateWrite(path+".connection", paired); err != nil {
			t.Fatal(err)
		}
		source := t.TempDir()
		folderCommand(t, path, "backup", "files", "--path", source, "--configure")
		config, _ := folderState(t, path)
		if err := os.MkdirAll(config.CacheDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := saveDaemonState(config.CacheDir, daemonState{PID: os.Getpid()}); err != nil {
			t.Fatal(err)
		}
		run, obs := startCLIReport(ctx, path, path, config, "backup", config.Jobs, newRunLog(io.Discard))
		if obs == nil {
			t.Fatal("no CLI observer")
		}
		finish := sync.OnceFunc(func() { obs.finish(nil) })
		defer finish()
		reportOperation(run, OperationProgress{Job: config.Jobs[0].Name, Phase: PhaseBackup, Done: 42, Total: 100})
		for _, running := range []bool{true, false} {
			if !running {
				finish()
			}
			busy, e := syncConsole(ctx, path, paired)
			if e != nil {
				t.Fatal(e)
			}
			r := <-reports
			if len(r.Plans) != 1 || busy != running {
				t.Fatal("missing or stale plan")
			}
			p := r.Plans[0]
			if p.Issue == "local-change" || p.LocalSources != 1 || p.Live == nil || len(p.Live.Jobs) != 1 || len(p.SourceNames) != 0 {
				t.Fatal("bad plan report", p)
			}
			if running && (p.Task != "backup" || p.Live.Origin != "cli" || p.Live.Current != p.Live.Jobs[0].ID || p.Done != 42) {
				t.Fatal("missing CLI progress", p)
			}
			if !running && (p.Task != "" || len(p.Events) != 1 || p.Events[0].Origin != "cli") {
				t.Fatal("missing CLI completion", p)
			}
		}
	})

}

func TestTerminalReplayBoundaries(t *testing.T) {
	now := time.Now()
	var q terminalReplay
	in := make(chan fleet.TerminalLine, 250)
	for i := range 250 {
		in <- fleet.TerminalLine{Seq: int64(i + 1), At: now, Code: "sql-table", Table: "orders", Job: strings.Repeat("a", 32), Level: "INFO"}
	}
	q.collect(in, now)
	b := q.batch(cliTarget{at: now, plan: "default"}, false)
	if len(q) != 192 || len(b.Lines) != 48 || b.Lines[0].Seq != 59 || q[191].Table != "" || !b.Valid(now) {
		t.Fatal("bad replay window")
	}
	q.collect(in, now.Add(6*time.Minute))
	if len(q) != 0 {
		t.Fatal("expired lines retained")
	}
}

func TestUnpairedAutomaticUpdateDoesNotRaceBackup(t *testing.T) {
	_, base, _ := manualFixture(t)
	if err := os.Remove(base + ".connection"); err != nil {
		t.Fatal(err)
	}
	backup, err := operationGate(base, false)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := idleUpdateGate(base); f != nil || !errors.Is(err, filelock.ErrBusy) {
		t.Fatal("swapped during backup", err)
	}
	backup.Close()
	swap, err := idleUpdateGate(base)
	if err != nil {
		t.Fatal(err)
	}
	defer swap.Close()
	if f, err := operationGate(base, false); f != nil || !errors.Is(err, filelock.ErrBusy) {
		t.Fatal("backup bypassed swap")
	}
}

func TestScheduledBackupPairedAfterStart(t *testing.T) {
	_, base, c := manualFixture(t)
	a, err := readConnection(base)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(base + ".connection"); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Hour)
	s := daemonState{Running: "backup", LastAttempt: at}
	s.beginReport(base, base, c, "backup", at, 1, 0)
	if s.ActiveRun != nil || s.terminal.late == nil {
		t.Fatal("missing enrollment watcher")
	}
	ctx := observeDaemonBackup(t.Context(), c.CacheDir, &s, newRunLog(io.Discard))
	f := attachCLI(ctx)
	if f == nil {
		t.Fatal("no feed")
	}
	defer f.finish(nil)
	if err = privateWrite(base+".connection", a); err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.sent: // Mock identity has no server, so the sender must stop after binding.
	case <-time.After(4 * time.Second):
		t.Fatal("no attachment")
	}
	p := fleet.Status{Name: "default", Task: "backup"}
	liveReport(base, a, c, s, &p)
	if f.target.owner != a.ID || p.Live.Ops.Run == nil || !p.Live.Ops.Run.At.Equal(f.target.at) || !at.Equal(f.target.at) {
		t.Fatal("scheduled start time lost")
	}
}

func TestUpdatePendingRequiresBusy(t *testing.T) {
	u := &fleet.UpdateStatus{Policy: "stable", Pending: true, Grant: strings.Repeat("a", 32)}
	if u.Valid() {
		t.Fatal("accepted inconsistent update status")
	}
	u.Busy = true
	if !(u.Valid()) || (fleet.Report{Version: "v0.4.10", Update: u}).CanUpdate() {
		t.Fatal("new work during drain")
	}
}
