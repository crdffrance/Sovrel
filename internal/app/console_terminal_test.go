package app

import (
	"encoding/json"
	"errors"
	"io"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTerminalFiltersBeforeTransport(t *testing.T) {
	const secret = "never-publish-password"
	f := &cliFeed{target: cliTarget{at: time.Now(), jobs: map[string]string{secret: strings.Repeat("a", 32)}}, queue: make(chan fleet.TerminalLine, 10)}
	journal := newRunLog(io.Discard)
	journal.feed = f
	journal.info("Exporting %s table %q...", secret, secret)
	journal.info("Exporting database %q with a global SQL read lock.", secret)
	journal.warn("Backup %s stopped: %v", secret, errors.New(secret))
	journal.warn("invalid export %v", secret)
	journal.info("%s", secret)
	journal.info("Index complete: %d file%s, about %s.", 1, "", secret)
	p := backupProgress{out: io.Discard, job: secret, feed: f, start: time.Now()}
	p.update(model.Stats{CurrentPath: secret, ProcessedBytes: 42, Files: 2})
	p.logLine = journal.info
	p.finish(true, model.Stats{CurrentPath: secret, ProcessedBytes: 42, ReusedBytes: 42, Files: 2})
	if len(f.queue) != 6 {
		t.Fatal("missing filtered events", len(f.queue))
	}
	for len(f.queue) > 0 {
		v := <-f.queue
		b, _ := json.Marshal(v)
		if !v.Valid() || strings.Contains(v.Render()+string(b), secret) {
			t.Fatal("unsafe event")
		}
	}
}

func TestTerminalPressureAndSQL(t *testing.T) {
	now := time.Now()
	f := &cliFeed{target: cliTarget{at: now}, queue: make(chan fleet.TerminalLine, 3)}
	for i := 0; i < 300; i++ {
		f.emit("INFO", "access", "")
	}
	if (<-f.queue).Seq != 298 {
		t.Fatal("producer did not retain recent lines")
	}
	m := sqlMeter{start: now.Add(-time.Second), table: "private-table"}
	m.bytes.Store(2048)
	p := backupProgress{sql: &m, job: "private-database", bytes: 4096, feed: f}
	f.progress(&p, model.Stats{UploadedBytes: 1024, ProcessedBytes: 1024})
	<-f.queue
	<-f.queue
	line := <-f.queue
	if !line.Valid() || !strings.Contains(line.Render(), "SQL 50%") || strings.Contains(line.Render(), "private") {
		t.Fatal("SQL stream")
	}
}
func TestConsoleCapacityAndAliases(t *testing.T) {
	var rows []capacitySample
	var d int64
	for day := int64(1); day <= 18; day++ {
		rows, d = capacityTrend(rows, capacitySample{day, 2300 - day*100})
	}
	if len(rows) > 15 || d < 5 || d > 6 {
		t.Fatal("forecast", d)
	}
	_, d = capacityTrend(rows, capacitySample{19, 2800})
	if d != 0 {
		t.Fatal("forecast during recovery")
	}
	for _, bad := range []string{"", "../path", "user@host", "db:password", "name\n", "a/b", "a\\b", "a;cmd", strings.Repeat("x", 41)} {
		if fleet.DisplayName(bad) {
			t.Fatal("invalid alias")
		}
	}
	if !fleet.DisplayName("Équipe 2 - Web") {
		t.Fatal("valid display name")
	}
}

func TestTableDisclosureIsExplicit(t *testing.T) {
	base := t.TempDir() + "/test"
	a := connection{ID: "test"}
	for _, step := range []struct {
		key, val string
		want     bool
	}{{"all", "on", false}, {"tables", "on", true}, {"tables", "off", false}, {"tables", "on", true}, {"all", "off", false}} {
		if err := controlCommand(base, a, []string{step.key, step.val}, io.Discard); err != nil || controls(base, a).Tables != step.want {
			t.Fatal(step, err)
		}
	}
	f := &cliFeed{target: cliTarget{tables: true, at: time.Now(), jobs: map[string]string{"db": strings.Repeat("a", 32)}}, queue: make(chan fleet.TerminalLine, 4)}
	for _, name := range []string{"orders_2026", "données", "../key", "user\nhidden", strings.Repeat("X", 65)} {
		f.capture("INFO", "Exporting %s table %q...", "db", name)
		l := <-f.queue
		if strings.Contains(l.Render(), name) != (name == "orders_2026" || name == "données") {
			t.Fatal(l)
		}
	}
}

func TestSlowPackTerminalProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &cliFeed{target: cliTarget{at: time.Now()}, queue: make(chan fleet.TerminalLine, 4)}
		var buf strings.Builder
		p := newBackupProgress(&buf, "docs", 1, 100)
		p.feed = f
		p.terminal = true
		for i := range 4 {
			p.update(model.Stats{ProcessedBytes: 100, PackWait: time.Duration(i) * time.Second})
			select {
			case l := <-f.queue:
				if l.Code != "progress" || l.Elapsed != int64(i) || l.Values[0] != "99%" || l.Values[4] != "0 B" {
					t.Fatal(l)
				}
			default:
				t.Fatalf("missing sample %d", i)
			}
			time.Sleep(time.Second)
		}
		if !strings.Contains(buf.String(), "processing pack 3s") || strings.Contains(buf.String(), "100%") {
			t.Fatal(buf.String())
		}
	})
}

func TestTerminalFileCountKeepsByteUnits(t *testing.T) {
	f := &cliFeed{target: cliTarget{at: time.Now()}, queue: make(chan fleet.TerminalLine, 1)}
	p := newBackupProgress(&strings.Builder{}, "docs", 10000, 0)
	p.single, p.approx = true, true
	f.progress(p, model.Stats{Files: 1250, ProcessedBytes: 2048})
	select {
	case l := <-f.queue:
		if l.Code != "progress" || l.Values[0] != "12%" || l.Values[1] != "2.0 KiB" || l.Values[2] != "--" || l.Values[3] != "1250" {
			t.Fatal(l)
		}
	default:
		t.Fatal("no progress event")
	}
}
