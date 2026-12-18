package app

import (
	"os"
	"testing"
	"time"
)

// Run only inside the disposable read-only Linux service fixture.
func TestLiveSystemRecords(t *testing.T) {
	if os.Getenv("SOVREL_READONLY_FIXTURE") != "container" || os.Geteuid() != 0 {
		t.Skip("requires isolated read-only system profile")
	}
	const profile = "/etc/sovrel/config.yaml"
	if _, err := os.Stat("/etc/sovrel/.disposable-test"); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".controls", ".connection", ""} {
		if systemRecord(profile+suffix) != profile+suffix {
			t.Fatal("moved local permission")
		}
	}
	const other = "/etc/sovrel/plans/site/config.yaml"
	for _, path := range []string{profile + ".connection-status", profile + ".last-start", profile + ".last-update", profile + ".console", other + ".console", other + ".timetable"} {
		if systemRecord(path) == path {
			t.Fatal(path)
		}
		now := time.Now().UTC()
		if err := privateWrite(path, now); err != nil {
			t.Fatal(err)
		}
		var got time.Time
		if e := privateRead(path, &got); e != nil || !got.Equal(now) {
			t.Fatal(path, e)
		}
	}
	if systemRecord(profile+".console") == systemRecord(other+".console") {
		t.Fatal("shared policy")
	}
	if privateWrite(profile+".controls", true) == nil {
		t.Fatal("agent can change local permission")
	}
}
