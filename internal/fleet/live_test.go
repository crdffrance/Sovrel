package fleet

import (
	"crypto/mldsa"
	"testing"
	"time"
)

func TestLiveSignedBoundaries(t *testing.T) {
	key, e := mldsa.GenerateKey(mldsa.MLDSA65())
	if e != nil {
		t.Fatal(e)
	}
	pub := key.PublicKey().Bytes()
	now := time.Now()
	x := Start{Agent: "one", Plan: "main", ID: 1, Grant: "local", Binding: "catalog", Nonce: "unique-random-nonce-01", Issued: now, Expires: now.Add(StartLifetime)}
	sig, e := x.Sign(key)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = sig.Start(pub, "one", now); e != nil {
		t.Fatal(e)
	}
	for _, at := range []time.Time{now.Add(-time.Second), x.Expires, x.Expires.Add(time.Second)} {
		if _, e = sig.Start(pub, "one", at); e == nil {
			t.Fatal("outside deadline")
		}
	}
	if _, e = sig.Start(pub, "other", now); e == nil {
		t.Fatal("wrong agent")
	}
	if _, e = sig.Timetable(pub, "one", now); e == nil {
		t.Fatal("wrong purpose")
	}
	sig.Payload[1] ^= 1
	if _, e = sig.Start(pub, "one", now); e == nil {
		t.Fatal("modified payload")
	}
	x.Expires = x.Expires.Add(time.Second)
	sig, _ = x.Sign(key)
	if _, e = sig.Start(pub, "one", now); e == nil {
		t.Fatal("excessive lifetime")
	}
}
func TestLiveRuleBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	l := LiveStatus{Binding: "v", Schedules: true, Jobs: []JobInfo{{"a", "files"}, {"b", "mysql"}}}
	for _, cron := range []string{"0 3 * * 2", "15 4 1 * *", "*/15 * * * *", "0 */2 * * *"} {
		if !l.Valid([]Rule{{Job: "b", Cron: cron}, {Job: "a", Watch: true}}, now) {
			t.Fatal(cron)
		}
	}
	for _, cron := range []string{"", "*/0 * * * *", "* * * * *", "0,49 * * * *", "0 1 31 2 *", "@every 1m", "CRON_TZ=Europe/Paris 1 4 * * *", "0 3 * * * /bin/sh", "0 0 0 * * *"} {
		if l.Valid([]Rule{{Cron: cron}}, now) {
			t.Fatal(cron)
		}
	}
	if l.Valid([]Rule{{Job: "b", Watch: true}}, now) || l.Valid([]Rule{{Job: "c", Cron: "0 * * * *"}}, now) || l.Valid([]Rule{{Watch: true}, {Watch: true}}, now) {
		t.Fatal("invalid source or duplicate")
	}
}

func TestLiveBatchPermissions(t *testing.T) {
	l := &LiveStatus{Binding: "v", Grant: "grant", Immediate: true, Jobs: []JobInfo{{"a", "files"}, {"b", "mysql"}}}
	if l.AcceptsStart("", []string{"a"}, false, false) {
		t.Fatal("old agent received a batch")
	}
	l.Ops = &Operations{}
	if !l.AcceptsStart("", []string{"a", "b"}, true, false) || !l.AcceptsStart("a", nil, false, false) || !l.AcceptsStart("", nil, false, false) {
		t.Fatal("valid selection rejected")
	}
	for _, jobs := range [][]string{{}, {""}, {"a", "a"}, {"a", "c"}} {
		if l.AcceptsStart("", jobs, false, false) {
			t.Fatal("invalid job set", jobs)
		}
	}
	if l.AcceptsStart("a", []string{"b"}, false, false) || l.AcceptsStart("", nil, true, false) || l.AcceptsStart("", []string{"a"}, false, true) {
		t.Fatal("grant bypass")
	}
	l.Ops.Protection = true
	if !l.AcceptsStart("", []string{"a"}, true, true) {
		t.Fatal("local grant ignored")
	}
	l.Immediate = false
	if l.AcceptsStart("", []string{"a"}, true, true) {
		t.Fatal("start while disabled")
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	x := Start{Jobs: []string{}}
	if _, err = x.Sign(key); err == nil {
		t.Fatal("empty selection signed")
	}
	now := time.Now()
	x = Start{Jobs: []string{"a", "b"}, Check: true, Hold: true, Agent: "a", Plan: "main", ID: 1, Grant: "grant", Binding: "v", Nonce: "unique-random-nonce-01", Issued: now, Expires: now.Add(StartLifetime)}
	sig, err := x.Sign(key)
	if err != nil {
		t.Fatal(err)
	}
	x.Hold = false
	other, err := x.Sign(key)
	if err != nil {
		t.Fatal(err)
	}
	sig.Payload = other.Payload
	if _, err = sig.Start(key.PublicKey().Bytes(), "a", now); err == nil {
		t.Fatal("modified batch accepted")
	}
}
func TestLiveTraceBounds(t *testing.T) {
	r := &Run{At: time.Now(), Task: "backup"}
	for i := range MaxLines + 1 {
		r.Add(r.At, "saved", "", int64(i))
	}
	if !r.Valid() || !r.Truncated || len(r.Lines) != MaxLines || r.Lines[0].Count != 1 {
		t.Fatal("unbounded trace")
	}
	r.Add(r.At, "not a diagnostic code", "", 0)
	if r.Valid() {
		t.Fatal("free-form text accepted")
	}
	r.Lines[len(r.Lines)-1] = Line{At: r.At, Code: "io", Job: "/private/location"}
	if r.Valid() {
		t.Fatal("raw job name accepted")
	}
}
