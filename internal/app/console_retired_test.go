package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestReconcileRemovedPlans(t *testing.T) {
	base := filepath.Join(t.TempDir(), "config.yaml")
	old := connection{ID: "test", Plans: []string{"default", "live"}}
	if err := privateWrite(base+".connection", old); err != nil {
		t.Fatal(err)
	}
	if removedConsolePlan(base, "default") {
		t.Fatal("missing cannot prove removal")
	}
	if err := privateWrite(base+".removed", struct{}{}); err != nil {
		t.Fatal(err)
	}
	if !removedConsolePlan(base, "default") {
		t.Fatal("retirement missing")
	}
	sent := []string{"default"}
	for _, ack := range [][]string{nil, {"live"}, {"default", "live"}} {
		if reconcileRemovedPlans(base, old, sent, ack) == nil {
			t.Fatal("accepted invalid acknowledgement")
		}
	}
	if err := os.WriteFile(base, []byte("active"), 0600); err != nil {
		t.Fatal(err)
	}
	if reconcileRemovedPlans(base, old, sent, sent) == nil {
		t.Fatal("accepted reactivated plan")
	}
	if err := os.Remove(base); err != nil {
		t.Fatal(err)
	}
	if err := reconcileRemovedPlans(base, old, sent, sent); err != nil {
		t.Fatal(err)
	}
	got, err := readConnection(base)
	if err != nil || !slices.Equal(got.Plans, []string{"live"}) {
		t.Fatal("wrong selection", err)
	}
}
