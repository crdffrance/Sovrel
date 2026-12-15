package app

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestMacPersonalAgentRecognizesFailedRegistration(t *testing.T) {
	r, _ := macRegistrationFor(macDesktopConfig)
	r.account = "alice"
	data := r.data("/Library/Logs/Sovrel")
	legacy := bytes.Replace(data, []byte(macProtectedCLI), []byte("/usr/local/bin/sovrel"), 1)
	report := r.service() + " = {\n\tactive count = 0\n\tpath = " + r.plist() + "\n\tstate = spawn scheduled\n\tprogram = /usr/local/bin/sovrel\n\tusername = alice\n\tlast exit code = 78: EX_CONFIG\n\tresource coalition = {\n\t\tstate = active\n\t\tactive count = 1\n\t}\n\tjob state = spawn failed\n}\n"
	if !r.canReload(legacy, data, r.jobState(report)) {
		t.Fatal("legacy failed personal job was not identified")
	}
	current := strings.Replace(report, "/usr/local/bin/sovrel", macProtectedCLI, 1)
	if !r.canReload(data, data, r.jobState(current)) {
		t.Fatal("matching plist does not imply a running agent")
	}
	running := strings.Replace(current, "spawn scheduled", "running", 1) + "\tpid = 412\n"
	if r.jobState(running) != macRunning || r.canReload(data, data, r.jobState(running)) {
		t.Fatal("must keep a running job")
	}
	for _, altered := range []string{
		"", report + "\tpid = 412\n", report + "\tpid = invalid\n",
		strings.Replace(report, "count = 0", "count = 1", 1),
		strings.Replace(report, "alice", "bob", 1),
		strings.Replace(report, "spawn failed", "waiting", 1),
		strings.Replace(report, "spawn scheduled", "running", 1),
		strings.Replace(report, r.plist(), "/tmp/other.plist", 1),
		strings.Replace(report, "/usr/local/bin/sovrel", "/tmp/sovrel", 1),
	} {
		if r.canReload(legacy, data, r.jobState(altered)) {
			t.Errorf("unsafe reload for %q", altered)
		}
	}
	if r.canReload(bytes.Replace(legacy, []byte("alice"), []byte("bob"), 1), data, macSpawnFailed) {
		t.Fatal("would reload another owner's job")
	}
	root, _ := macRegistrationFor(macSystemConfig)
	if root.canReload(data, data, macSpawnFailed) {
		t.Fatal("personal repair applied to the system agent")
	}
}

// Read only. Opt in on a Mac with a stale launchd entry to test the actual
// launchctl output and the exact installed plist without interrupting any job.
func TestMacInspectFailedPersonalAgent(t *testing.T) {
	if os.Getenv("SOVREL_TEST_FAILED_PERSONAL_AGENT") != "1" {
		t.Skip("requires a failed personal launchd job")
	}
	r, _ := macRegistrationFor(macDesktopConfig)
	owner, _, err := macAgentAccount(macDesktopAdmin)
	if err != nil {
		t.Fatal(err)
	}
	r.account = owner
	state, err := r.inspect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	plist, err := os.ReadFile(r.plist())
	if err != nil {
		t.Fatal(err)
	}
	if !r.canReload(plist, r.data("/Library/Logs/Sovrel"), state) {
		t.Fatalf("expected a repairable personal job, got %d", state)
	}
	root, _ := macRegistrationFor(macSystemConfig)
	if state, err := root.inspect(t.Context()); err != nil || state != macRunning {
		t.Fatalf("expected separate active system agent: %v %v", state, err)
	}
}
