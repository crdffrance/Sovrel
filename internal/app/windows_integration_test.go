//go:build windows

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestAgentAbsentFromList(t *testing.T) {
	for _, test := range []struct {
		list            string
		absent, invalid bool
	}{
		{`"\SovrelUpdater","N/A","Ready"`, true, false},
		{`"\Vendor\SovrelAgent","N/A","Ready"`, true, false},
		{`"\SovrelUpdater","N/A","Prêt"` + "\r\n" + `"\sovrelAGENT","N/A","En attente"`, false, false},
		{"", false, true},
		{"Accès refusé", false, true},
	} {
		got, err := agentAbsentFromList(test.list)
		if got != test.absent || (err != nil) != test.invalid {
			t.Fatalf("list %q returned %v, %v", test.list, got, err)
		}
	}
}

// Use a real volume ancestor outside ProgramData. Only the new, private
// child is created and removed. The drive ACL must stay untouched.
func TestInstalledWindowsAgentVolume(t *testing.T) {
	if os.Getenv("SOVREL_AGENT_TEST_ACCOUNT") != "LocalSystem" || os.Getenv("SOVREL_AGENT_TEST_CONFIG") == "" || os.Getenv("SOVREL_AGENT_TEST_CLI") == "" {
		t.Skip("requires the installed agent on a disposable Windows machine")
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.VolumeName(system)+`\`, "Sovrel-test-"+rand.Text())
	sd, err := windows.SecurityDescriptorFromString("O:BAD:P(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)")
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	if err := windows.CreateDirectory(name, sa); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	runInstalledAgentBackupRestore(t, dir)
}

func TestWindowsCacheMigration(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "cache")
	old := cache + ".pre-system-agent-20261216-091040.275102200"
	other := cache + ".pre-system-agent-20261301-000000.000000000"
	for _, dir := range []string{old, cache} {
		if err := os.MkdirAll(filepath.Join(dir, "nested"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "nested", "data"), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(other, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		if err := replaceUntrustedWindowsCache(cache); err != nil {
			t.Fatal(err)
		}
		if err := checkWindowsAgentPath(cache, true, false); err != nil {
			t.Fatalf("migrated cache is not trusted by LocalSystem: %v", err)
		}
		if entries, err := os.ReadDir(cache); err != nil || len(entries) != 0 {
			t.Fatalf("new cache is not empty: %v", err)
		}
	} else {
		// A normal account may protect its own test archives but cannot
		// provision a new LocalSystem cache.
		if err := os.Rename(cache, cache+".pre-system-agent-20261216-091137.389353800"); err != nil {
			t.Fatal(err)
		}
		if err := protectPreviousWindowsCaches(cache); err != nil {
			t.Fatal(err)
		}
	}
	archives, err := filepath.Glob(cache + ".pre-system-agent-*")
	if err != nil || len(archives) != 3 {
		t.Fatalf("unexpected archived caches: %v, %v", archives, err)
	}
	for _, dir := range archives {
		if dir == other {
			continue
		}
		sub := filepath.Join(dir, "nested")
		for _, path := range []string{dir, sub} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := privatefile.CheckDirectory(path, info); err != nil {
				t.Fatal(err)
			}
		}
		if data, err := os.ReadFile(filepath.Join(sub, "data")); err != nil || string(data) != "keep" {
			t.Fatalf("lost archived content: %v", err)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(old, "redirect")); err != nil {
		t.Logf("directory link unavailable: %v", err)
	} else if err := protectPreviousWindowsCaches(cache); err == nil {
		t.Fatal("accepted a link in an archived cache")
	}
}

func TestWindowsAgentReportsStartupFailure(t *testing.T) {
	if user, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && user.User.Sid.String() == windowsSystemSID {
		t.Skip("LocalSystem only runs the installed agent executable")
	}
	root := t.TempDir()
	configPath := filepath.Join(root, "config.yaml")
	cacheDir := filepath.Join(root, "cache")
	localVault := filepath.Join(root, "vault.json")
	if err := os.Mkdir(cacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		localVault:                "{}",
		daemonStatePath(cacheDir): "{invalid-state",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	config, err := yaml.Marshal(Config{
		Host: "windows-agent-test", CacheDir: cacheDir, LocalVault: localVault,
		BackupInterval: "off", VerifyInterval: "off", PruneInterval: "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- runPlanSupervisorWithInterval(ctx, configPath, io.Discard, io.Discard, time.Minute) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	err = waitForWindowsAgent(t.Context(), configPath, cacheDir, started)
	if err == nil || !strings.Contains(err.Error(), "read daemon state") {
		t.Fatalf("the caller did not receive the worker error: %v", err)
	}
	state, _ := ReadDesktopPlan(configPath)
	if state.AgentRunning || !strings.Contains(state.AgentError, "read daemon state") {
		t.Fatalf("unexpected desktop startup status: %+v", state)
	}
}

func TestWindowsDaemonStateSurvivesConcurrentReader(t *testing.T) {
	cacheDir := t.TempDir()
	if err := saveDaemonState(cacheDir, daemonState{PID: 1}); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(daemonStatePath(cacheDir))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { released <- windows.CloseHandle(reader) })
	saveErr := saveDaemonState(cacheDir, daemonState{PID: 2})
	if err := errors.Join(saveErr, <-released); err != nil {
		t.Fatal(err)
	}
	state, err := readDaemonState(cacheDir)
	if err != nil || state.PID != 2 {
		t.Fatalf("expected the new state after releasing the reader, got %+v: %v", state, err)
	}
}

func TestWindowsDaemonStateReadWaitsForSharingLock(t *testing.T) {
	cacheDir := t.TempDir()
	if err := saveDaemonState(cacheDir, daemonState{PID: 1}); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(daemonStatePath(cacheDir))
	if err != nil {
		t.Fatal(err)
	}
	writer, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { released <- windows.CloseHandle(writer) })
	state, readErr := readDaemonState(cacheDir)
	if err := errors.Join(readErr, <-released); err != nil {
		t.Fatal(err)
	}
	if state.PID != 1 {
		t.Fatalf("expected the last published state, got %+v", state)
	}
}

func TestWindowsLocalRoundTrip(t *testing.T) {
	root := t.TempDir()
	if err := privatefile.Restrict(root, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("Windows local repository round trip\n")
	file := filepath.Join(source, "file.txt")
	if err := os.WriteFile(file, content, 0600); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(root, "private.json")
	public := filepath.Join(root, "public.json")
	if err := vault.Keygen(private, public); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("A Windows integration test phrase of sufficient length\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(secret, 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.yaml")
	config := Config{Host: "windows-test", Repository: store.Config{LocalPath: filepath.Join(root, "repository"), Prefix: "sovrel/windows-test"}, CacheDir: filepath.Join(root, "cache"), LocalVault: filepath.Join(root, "vault.json"), SecretFile: secret, SecretMode: "phrase", PublicKey: public, Encryption: "aes-256-gcm", RetentionDays: 30}
	config.Jobs = []model.Job{{Path: source}}
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(configPath, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(command ...string) []byte {
		t.Helper()
		var out, log bytes.Buffer
		args := append([]string{"--config", configPath}, command...)
		if err := Run(t.Context(), args, &out, &log); err != nil {
			t.Fatalf("%v: %v\n%s\n%s", command, err, out.String(), log.String())
		}
		return out.Bytes()
	}
	backup := func() (string, model.Stats) {
		t.Helper()
		var result struct {
			Snapshot string
			Stats    model.Stats
		}
		if err := json.NewDecoder(bytes.NewReader(run("backup", "--all"))).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result.Snapshot, result.Stats
	}
	run("init")
	first, cold := backup()
	if cold.ReadBytes != int64(len(content)) || cold.UploadedBytes == 0 {
		t.Fatalf("initial backup: %+v", cold)
	}
	_, warm := backup()
	if warm.ReadBytes != 0 || warm.UploadedBytes != 0 || warm.ReusedBytes != int64(len(content)) {
		t.Fatalf("unchanged backup: %+v", warm)
	}
	writer, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	_, open := backup()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if open.ReadBytes != int64(len(content)) || open.UploadedBytes != 0 {
		t.Fatalf("backup while file is open for writing: %+v", open)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	updated := bytes.Clone(content)
	updated[0] = 'w'
	if err := os.WriteFile(file, updated, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	latest, changed := backup()
	if changed.ReadBytes != int64(len(updated)) || changed.UploadedBytes == 0 {
		t.Fatalf("backup after a same-size edit with preserved last-write time: %+v", changed)
	}
	run("verify", "--full")
	for _, point := range []struct {
		id   string
		want []byte
	}{{first, content}, {latest, updated}} {
		dest := filepath.Join(root, "restore-"+point.id)
		run("restore", point.id, "--to", dest)
		restored, err := os.ReadFile(filepath.Join(dest, "source", "file.txt"))
		if err != nil || !bytes.Equal(restored, point.want) {
			t.Fatalf("restored file: %q, %v", restored, err)
		}
	}
	checkWindowsPartialBackup(t, configPath, config.CacheDir, file)
}

func checkWindowsPartialBackup(t *testing.T, configPath, cacheDir, lockedPath string) {
	t.Helper()
	keep := filepath.Join(filepath.Dir(lockedPath), "readable.txt")
	if err := os.WriteFile(keep, []byte("still backed up"), 0600); err != nil {
		t.Fatal(err)
	}
	locked, err := os.OpenFile(lockedPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Close()
	if err := filelock.Lock(locked); err != nil {
		t.Fatal(err)
	}
	defer filelock.Unlock(locked)
	var output, log bytes.Buffer
	run := func(args ...string) error {
		output.Reset()
		log.Reset()
		return Run(t.Context(), append([]string{"--config", configPath}, args...), &output, &log)
	}
	if err := run("backup", "--all", "--skip-locked-files=false"); !errors.Is(err, engine.ErrSourceFileLocked) {
		t.Fatalf("strict override accepted a locked file: %v", err)
	}
	if result, ok := run("backup", "--all").(PartialBackupError); !ok || result.SkippedLockedFiles != 1 || !strings.Contains(log.String(), `Skipped locked source entry "source/file.txt"`) {
		t.Fatalf("expected a partial backup with a warning: %v\n%s", result, log.String())
	}
	points, err := (DesktopHistory{ConfigPath: configPath}).Snapshots(t.Context())
	if err != nil || len(points) == 0 || points[0].SkippedLockedFiles != 1 || !strings.Contains(strings.Join(points[0].SkippedLockedPaths, " "), "file.txt") {
		t.Fatalf("partial point did not preserve the omission: %v, %v", points, err)
	}
	dest := filepath.Join(t.TempDir(), "restore")
	if err := run("verify", "--full"); err != nil {
		t.Fatal(err)
	}
	if err := run("restore", "latest", "--to", dest); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dest, "source", "readable.txt")); err != nil || string(data) != "still backed up" {
		t.Fatalf("restored readable file: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "source", "file.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the partial restore included the locked file: %v", err)
	}
	if err := run("agent", "schedule", "--backup", "1h", "--verify", "off", "--prune", "off"); err != nil {
		t.Fatal(err)
	}
	if err := saveManualBackup(cacheDir, time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	done := make(chan error, 1)
	go func() { done <- runDaemon(ctx, configPath, io.Discard, io.Discard) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stop test agent: %v", err)
		}
	}()
	for ctx.Err() == nil {
		state, err := readDaemonState(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		if !state.LastSuccess.IsZero() {
			if state.SkippedLockedFiles != 1 || state.LastError != "" || plannedBackup(time.Now(), state, Config{BackupInterval: "1h"}).Before(time.Now().Add(59*time.Minute)) {
				t.Fatalf("expected partial status and the normal backup schedule: %+v", state)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the agent did not record its partial backup")
}
