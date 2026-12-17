package fleet

import (
	"crypto/mldsa"
	"strings"
	"testing"
	"time"
)

func TestSignedPolicies(t *testing.T) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Host: "agent", Invite: "one-time"}
	if err = req.Prove(key); err != nil {
		t.Fatal(err)
	}
	pub, err := req.Check()
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "changed"
	if _, err = req.Check(); err == nil {
		t.Fatal("accepted altered enrollment")
	}
	now := time.Now()
	p := Policy{Agent: "agent", Plan: "default", Revision: 1, Expires: now.Add(time.Hour)}
	signed, err := Sign(key, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = signed.Open(pub.Bytes(), "agent", now); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		agent string
		at    time.Time
	}{{"other", now}, {"agent", p.Expires}, {"agent", now.Add(-32 * 24 * time.Hour)}} {
		if _, err = signed.Open(pub.Bytes(), test.agent, test.at); err == nil {
			t.Fatal("accepted wrong recipient or expiry")
		}
	}
	signed.Payload[0] ^= 1
	if _, err = signed.Open(pub.Bytes(), "agent", now); err == nil {
		t.Fatal("accepted tampered message")
	}
}
func TestClosedProtocol(t *testing.T) {
	for _, s := range []string{`{"Run":true}`, `{"Settings":{"Encryption":"x"}}`, `{"Settings":{"Repository":"x"}}`, `{}{}`, strings.Repeat(" ", 1<<20) + "{}"} {
		if Decode(strings.NewReader(s), new(Policy)) == nil {
			t.Fatal("accepted unsupported payload")
		}
	}
}
