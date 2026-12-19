// Compiled in isolation by tests/console-compat.sh against each real protocol.
package compat

import (
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"strings"
	"testing"
	"time"

	current "sovrel.local/sovrel/current"
	peer "sovrel.local/sovrel/peer"
)

func message(t *testing.T, data any) *bytes.Reader {
	t.Helper()
	buf, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf)
}

func TestReportsAndReconnection(t *testing.T) {
	now := time.Now().UTC()
	source := strings.Repeat("a", 32)
	point := strings.Repeat("b", 64)
	trace := &peer.Run{Task: "backup", At: now, Selected: []string{source}, Total: 1, Finished: 1}
	event := peer.Event{At: now, Task: "backup", Result: "complete", PointCount: 17, Trace: trace}
	for range 16 {
		event.Points = append(event.Points, peer.Point{Source: source, ID: point, Kind: "files", Created: now})
	}
	report := peer.Report{Host: "test", Platform: "linux", Plans: []peer.Status{{Name: "default", Events: []peer.Event{event}}}}
	for _, full := range []bool{false, true, true} {
		if !full {
			report.Plans[0].Events = []peer.Event{{At: now, Task: "backup", Result: "complete", PointCount: 17}}
		} else {
			report.Plans[0].Events = []peer.Event{event}
		}
		var received current.Report
		if err := current.Decode(message(t, report), &received); err != nil {
			t.Fatal(err)
		}
		e := received.Plans[0].Events[0]
		if e.PointCount != 17 || !e.At.Equal(now) || !e.Trace.Valid() || e.Result != "complete" {
			t.Fatal("invalid history")
		}
		if full && (len(e.Points) != 16 || e.Points[0].ID != point || e.Points[0].Source != source || e.Trace == nil) {
			t.Fatal("lost source details")
		}
		if !full && (len(e.Points) != 0 || e.Trace != nil) {
			t.Fatal("invented details")
		}
		var roundtrip peer.Report
		if err := peer.Decode(message(t, received), &roundtrip); err != nil {
			t.Fatal(err)
		}
		if !roundtrip.Plans[0].Events[0].Trace.Valid() {
			t.Fatal("invalid returned trace")
		}
	}
}

func TestSignedScheduleBothDirections(t *testing.T) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	policy := current.Policy{Agent: "test", Plan: "default", Revision: 9, Expires: now.Add(time.Hour), Settings: current.Settings{Backup: "6h", Verify: "7d"}}
	signed, err := current.Sign(key, policy)
	if err != nil {
		t.Fatal(err)
	}
	var response peer.Answer
	if err := peer.Decode(message(t, current.Answer{Policies: []current.Signed{signed}}), &response); err != nil {
		t.Fatal(err)
	}
	pub := key.PublicKey().Bytes()
	previous, err := response.Policies[0].Open(pub, "test", now)
	if err != nil || previous.Settings.Verify != "7d" || previous.Settings.Backup != "6h" {
		t.Fatal("schedule not accepted", err)
	}
	reply, err := peer.Sign(key, previous)
	if err != nil {
		t.Fatal(err)
	}
	var decoded current.Answer
	if err := current.Decode(message(t, peer.Answer{Policies: []peer.Signed{reply}}), &decoded); err != nil {
		t.Fatal(err)
	}
	check := decoded.Policies[0]
	if p, err := check.Open(pub, "test", now); err != nil || p.Revision != 9 || p.Plan != "default" {
		t.Fatal("lost policy", err)
	}
	check.Payload[0] ^= 1
	if _, err := check.Open(pub, "test", now); err == nil {
		t.Fatal("accepted altered policy")
	}
}
