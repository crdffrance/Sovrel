package fleet

import (
	"crypto/mldsa"
	"strings"
	"testing"
	"time"
)

func TestLiveUpdateBoundaries(t *testing.T) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	pub := key.PublicKey().Bytes()
	at := time.Now()
	x := UpdateRequest{Agent: "one", ID: 2, Nonce: "fresh-request-nonce-01", Grant: strings.Repeat("a", 32), Issued: at, Expires: at.Add(StartLifetime)}
	sig, err := x.Sign(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sig.Update(pub, x.Agent, x.Grant, at); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id, grant string
		now       time.Time
	}{
		{"other", x.Grant, at}, {x.Agent, "", at}, {x.Agent, strings.Repeat("b", 32), at}, {x.Agent, x.Grant, at.Add(-time.Millisecond)}, {x.Agent, x.Grant, x.Expires},
	} {
		if _, err = sig.Update(pub, test.id, test.grant, test.now); err == nil {
			t.Fatal("accepted out-of-scope request")
		}
	}
	if _, err = sig.Start(pub, x.Agent, at); err == nil {
		t.Fatal("update accepted as backup")
	}
	forged, _ := signLive(key, "sovrel-start-v1", x)
	if _, err = forged.Update(pub, x.Agent, x.Grant, at); err == nil {
		t.Fatal("wrong signature domain")
	}
	sig.Payload[1] ^= 1
	if _, err = sig.Update(pub, x.Agent, x.Grant, at); err == nil {
		t.Fatal("tampered payload")
	}
	x.Expires = x.Expires.Add(time.Second)
	sig, _ = x.Sign(key)
	if _, err = sig.Update(pub, x.Agent, x.Grant, at); err == nil {
		t.Fatal("extended lifetime")
	}
	for _, u := range []*UpdateStatus{nil, {}, {Policy: "off", Grant: x.Grant}, {Policy: "preview", Busy: true, Grant: x.Grant}, {Policy: "stable", Grant: x.Grant, Result: "running", Request: 1}, {Policy: "stable", Grant: x.Grant, Result: "raw log", Request: 1}} {
		if (Report{Version: "v1", Update: u}).CanUpdate() {
			t.Fatal("invalid update status accepted")
		}
	}
	r := Report{Version: "v1", Update: &UpdateStatus{Policy: "stable", Grant: x.Grant}}
	if !r.CanUpdate() {
		t.Fatal("valid status rejected")
	}
	r.Plans = []Status{{}, {Task: "backup"}}
	if r.CanUpdate() {
		t.Fatal("running plan ignored")
	}
}
