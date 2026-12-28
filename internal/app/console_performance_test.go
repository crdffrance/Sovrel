package app

import (
	"encoding/json"
	"sovrel.local/sovrel/internal/fleet"
	"testing"
	"time"
)

func TestPerformanceNegotiation(t *testing.T) {
	m := &fleet.RunMetrics{Version: "v1", Storage: "S3"}
	r := &fleet.Run{Task: "backup", At: time.Now(), Metrics: m}
	s := daemonState{ActiveRun: r}
	p := OperationProgress{Phase: PhaseSaved}
	p.Stats.CacheHitFiles = 5
	p.Stats.SourceReadFiles = 1
	p.Stats.MetadataBytes = 61
	s.traceProgress(p, time.Now())
	s.traceProgress(p, time.Now())
	if r.Metrics.Metadata != 122 || r.Metrics.Hits != 10 || r.Metrics.Reads != 2 || m.Hits != 0 {
		t.Fatal(r.Metrics)
	}
	x := fleet.Report{Plans: []fleet.Status{{Inventory: &fleet.Inventory{ConfiguredCipher: "off", Deferred: true}, Live: &fleet.LiveStatus{Ops: &fleet.Operations{Run: r, FileMetrics: &fleet.FileMetrics{ReadBytes: 3, S3IndexMS: 310}}}, Events: []fleet.Event{{Trace: r}}}}}
	before, _ := json.Marshal(x)
	y := x
	if !optionalCounters[0](&y) || stripPerformance(&y) {
		t.Fatal("strip")
	}
	after, _ := json.Marshal(x)
	if string(before) != string(after) {
		t.Fatal("changed original")
	}
	q := y.Plans[0]
	if q.Live.Ops.Run.Metrics != nil || q.Live.Ops.FileMetrics.ReadBytes != 3 || q.Live.Ops.FileMetrics.S3IndexMS != 0 || q.Inventory.Deferred || q.Inventory.ConfiguredCipher != "" || q.Events[0].Trace.Metrics != nil {
		t.Fatal("legacy fallback")
	}
	for _, cfg := range []Config{{Encryption: "off"}, {Encryption: "xchacha20-poly1305"}, {Encryption: "aes-256-gcm"}} {
		if consoleInventory(cfg).ConfiguredCipher != cfg.Encryption {
			t.Fatal(cfg.Encryption)
		}
	}
	if consoleInventory(Config{Encryption: "on", encryptionDefaulted: true}).ConfiguredCipher != "" {
		t.Fatal("unknown")
	}
}
