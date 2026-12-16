package app

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestPlanDestinationLabel(t *testing.T) {
	local := filepath.Join(t.TempDir(), "External Backup")
	for _, tt := range []struct {
		repository store.Config
		label      string
	}{
		{store.Config{LocalPath: local, Prefix: "sovrel/host/generated"}, "Local · External Backup"},
		{store.Config{Bucket: "backups", Prefix: "sovrel/host/generated"}, "S3 · backups"},
		{store.Config{SMB: &store.SMBConfig{Share: "//nas/backups"}, Prefix: "sovrel/host/generated"}, "//nas/backups"},
		{store.Config{SMB: &store.SMBConfig{Share: "//nas/backups", Port: 1445}, Prefix: "sovrel/host/generated"}, "//nas:1445/backups"},
	} {
		c := Config{Repository: tt.repository}
		if got := planDestinationLabel(c); got != tt.label {
			t.Errorf("destination label = %q, want %q", got, tt.label)
		}
		if !strings.HasSuffix(filepath.ToSlash(planDestination(c)), "sovrel/host/generated") {
			t.Errorf("full repository location lost its prefix: %q", planDestination(c))
		}
	}
}

func TestIndependentPlansBackupVerifyRestore(t *testing.T) {
	root := t.TempDir()
	base := setupLayout{
		admin: filepath.Join(root, "admin"), kit: filepath.Join(root, "recovery"),
		cache: filepath.Join(root, "admin", "cache"), vault: filepath.Join(root, "admin", "vault.json"),
		secret: filepath.Join(root, "admin", "secret"), public: filepath.Join(root, "admin", "recovery-public.json"),
		config: filepath.Join(root, "admin", "config.yaml"),
	}
	for _, dir := range []string{base.admin, base.kit} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := vault.Keygen(filepath.Join(base.kit, "private.json"), filepath.Join(base.kit, "public.json")); err != nil {
		t.Fatal(err)
	}
	public, err := os.ReadFile(filepath.Join(base.kit, "public.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base.public, public, 0600); err != nil {
		t.Fatal(err)
	}
	firstSource := filepath.Join(root, "photos")
	secondSource := filepath.Join(root, "documents")
	for _, dir := range []string{firstSource, secondSource} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(firstSource, "one.txt"), []byte("photo plan"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secondSource, "two.txt"), []byte("document plan"), 0600); err != nil {
		t.Fatal(err)
	}
	first := DesktopSetup{Host: "plan-host", Source: firstSource, RepositoryType: "local", LocalPath: filepath.Join(root, "repo-one"), Phrase: "A sufficiently long plan test phrase one", BackupInterval: "daily"}
	if _, err := setupDesktopWithLayout(context.Background(), first, base); err != nil {
		t.Fatal(err)
	}
	secondLayout, err := planLayout(base, "Documents")
	if err != nil {
		t.Fatal(err)
	}
	if err := preparePlanIdentity(secondLayout); err != nil {
		t.Fatal(err)
	}
	second := DesktopSetup{Host: "plan-host", Source: secondSource, RepositoryType: "local", LocalPath: filepath.Join(root, "repo-two"), Phrase: "A sufficiently long plan test phrase two", BackupInterval: "6h"}
	if _, err := setupDesktopWithLayout(context.Background(), second, secondLayout); err != nil {
		t.Fatal(err)
	}
	plans, err := ListPlans(base.config)
	if err != nil || len(plans) != 2 || plans[0].Name != "default" || plans[1].Name != "Documents" {
		t.Fatalf("plans=%+v err=%v", plans, err)
	}
	infos, err := ListPlanInfo(base.config)
	if err != nil || len(infos) != 2 || infos[1].Schedule != "6h" || infos[1].Destination == "" || infos[1].DestinationLabel != "Local · repo-two" || infos[1].Sources != 1 {
		t.Fatalf("plan information=%+v err=%v", infos, err)
	}
	if _, err := PlanConfigPath(base.config, "../escape"); err == nil {
		t.Fatal("accepted plan traversal")
	}
	if err := os.Symlink(secondLayout.admin, filepath.Join(plansRoot(base.config), "linked")); err == nil {
		if _, err := PlanConfigPath(base.config, "linked"); err == nil {
			t.Fatal("accepted a symlinked plan")
		}
		plans, err = ListPlans(base.config)
		if err != nil || len(plans) != 2 {
			t.Fatalf("followed symlink: %+v %v", plans, err)
		}
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	firstConfig, err := readConfig(base.config)
	if err != nil {
		t.Fatal(err)
	}
	secondConfig, err := readConfig(secondLayout.config)
	if err != nil {
		t.Fatal(err)
	}
	if firstConfig.LocalVault == secondConfig.LocalVault || firstConfig.Repository.LocalPath == secondConfig.Repository.LocalPath || firstConfig.BackupInterval == secondConfig.BackupInterval {
		t.Fatal("plans share identity, destination or schedule")
	}
	for _, protected := range []string{base.admin, secondLayout.admin, secondLayout.kit, secondConfig.Repository.LocalPath} {
		found := false
		for _, actual := range secondConfig.ProtectedPaths {
			if actual == protected {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("plan does not protect %s", protected)
		}
	}
	t.Setenv("SOVREL_CONFIG", base.config)
	for _, tc := range []struct{ plan, source, filename, content string }{
		{"default", firstSource, "one.txt", "photo plan"},
		{"Documents", secondSource, "two.txt", "document plan"},
	} {
		for _, args := range [][]string{{"backup", "--all"}, {"verify", "--full"}, {"restore", "latest", "--to", filepath.Join(root, "restore-"+tc.plan)}} {
			command := append([]string{"--plan", tc.plan}, args...)
			var out, log bytes.Buffer
			if err := Run(context.Background(), command, &out, &log); err != nil {
				t.Fatalf("%s %v: %v\n%s\n%s", tc.plan, args, err, out.String(), log.String())
			}
		}
		restored := filepath.Join(root, "restore-"+tc.plan, filepath.Base(tc.source), tc.filename)
		if data, err := os.ReadFile(restored); err != nil || string(data) != tc.content {
			t.Fatalf("restored %s: %q, %v", restored, data, err)
		}
		other := "one.txt"
		if tc.plan == "default" {
			other = "two.txt"
		}
		if _, err := os.Stat(filepath.Join(root, "restore-"+tc.plan, filepath.Base(tc.source), other)); !os.IsNotExist(err) {
			t.Fatalf("cross-plan restore included %s: %v", other, err)
		}
	}
	exact, e := VersionsForSource(t.Context(), base.config, filepath.Join(secondSource, "two.txt"))
	if e != nil || len(exact) != 1 || exact[0].Plan != "Documents" {
		t.Fatal("file manager lookup", exact, e)
	}
	if unrelated, e := VersionsForSource(t.Context(), base.config, filepath.Join(root, "two.txt")); e != nil || len(unrelated) != 0 {
		t.Fatal("incorrect source match", unrelated, e)
	}
	hits, err := SearchAllPlans(t.Context(), base.config, ".txt")
	if err != nil || len(hits) != 2 || hits[0].Plan == hits[1].Plan || hits[0].Plan == "" || hits[1].Plan == "" {
		t.Fatalf("cross-plan search: %v %v", hits, err)
	}
	if err = os.Rename(second.LocalPath, second.LocalPath+"-offline"); err != nil {
		t.Fatal(err)
	}
	hits, err = SearchAllPlans(t.Context(), base.config, ".txt")
	if err == nil || len(hits) != 1 || hits[0].Plan != "default" {
		t.Fatal("lost partial results", hits, err)
	}
	if err = os.Rename(second.LocalPath+"-offline", second.LocalPath); err != nil {
		t.Fatal(err)
	}
	var out, log bytes.Buffer
	if err := Run(context.Background(), []string{"plan", "list"}, &out, &log); err != nil || !strings.Contains(out.String(), "Documents") {
		t.Fatalf("plan list: %v %s", err, out.String())
	}
	for _, config := range []string{base.config, secondLayout.config} {
		out.Reset()
		log.Reset()
		if err := Run(context.Background(), []string{"--config", config, "agent", "schedule", "--backup", "off", "--verify", "7d", "--prune", "off"}, &out, &log); err != nil {
			t.Fatalf("disable immediate scheduled backup: %v %s", err, log.String())
		}
	}
	agentCtx, stop := context.WithCancel(context.Background())
	defer stop()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- runPlanSupervisorWithInterval(agentCtx, base.config, io.Discard, io.Discard, 20*time.Millisecond)
	}()
	deadline := time.Now().Add(4 * time.Second)
	for {
		firstRunning, firstErr := daemonRunning(firstConfig.CacheDir)
		secondRunning, secondErr := daemonRunning(secondConfig.CacheDir)
		if firstErr != nil || secondErr != nil {
			t.Fatalf("agent locks: %v %v", firstErr, secondErr)
		}
		if firstRunning && secondRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("both plan schedulers did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	thirdLayout, err := planLayout(base, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if err := preparePlanIdentity(thirdLayout); err != nil {
		t.Fatal(err)
	}
	third := DesktopSetup{Host: "plan-host", Source: secondSource, RepositoryType: "local", LocalPath: filepath.Join(root, "repo-three"), Phrase: "A sufficiently long plan test phrase three", BackupInterval: "off"}
	if _, err := setupDesktopWithLayout(context.Background(), third, thirdLayout); err != nil {
		t.Fatal(err)
	}
	thirdConfig, err := readConfig(thirdLayout.config)
	if err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for {
		running, err := daemonRunning(thirdConfig.CacheDir)
		if err != nil {
			t.Fatal(err)
		}
		if running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("new plan scheduler was not discovered")
		}
		time.Sleep(20 * time.Millisecond)
	}
	saved, err := RemovePlan(base.config, "default")
	if err != nil || !PlanRemoved(base.config) {
		t.Fatalf("remove the default plan: %v", err)
	}
	if _, err := readConfig(saved); err != nil {
		t.Fatalf("saved plan settings: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base.kit, "private.json")); err != nil {
		t.Fatalf("removed plan lost its recovery kit: %v", err)
	}
	if _, active, err := agentEnableConfig(base.config); err != nil || active != thirdLayout.config {
		t.Fatalf("background agent after removing the default: %s, %v", active, err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for {
		removedRunning, removedErr := daemonRunning(firstConfig.CacheDir)
		remainingRunning, remainingErr := daemonRunning(secondConfig.CacheDir)
		if removedErr != nil || remainingErr != nil || !remainingRunning {
			t.Fatalf("removing the default interrupted the other plans: %v, %v", removedErr, remainingErr)
		}
		if !removedRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("removed plan scheduler did not stop")
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	select {
	case err := <-agentDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("plan schedulers did not stop")
	}
}

func TestPlanSupervisorWaitsForFirstPlan(t *testing.T) {
	base := t.TempDir()
	config := filepath.Join(base, "config.yaml")
	if _, active, err := agentEnableConfig(config); err != nil || active != "" {
		t.Fatalf("new installation should allow an idle agent: %q, %v", active, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runPlanSupervisorWithInterval(ctx, config, io.Discard, io.Discard, 10*time.Millisecond)
	}()
	cache := filepath.Join(base, "cache")
	vault := filepath.Join(base, "vault.json")
	encoded, err := yaml.Marshal(map[string]string{
		"host": "agent-test", "backup_interval": "off", "verify_interval": "off",
		"prune_interval": "off", "cache_dir": cache, "local_vault": vault,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if _, active, err := agentEnableConfig(config); err != nil || active != "" {
		t.Fatalf("uninitialized plan should leave the agent idle: %q, %v", active, err)
	}
	if err := os.WriteFile(vault, nil, 0600); err != nil {
		t.Fatal(err)
	}

	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("idle supervisor exited: %v", err)
		case <-deadline.C:
			t.Fatal("supervisor did not start the first initialized plan")
		case <-ticker.C:
			running, err := daemonRunning(cache)
			if err != nil {
				t.Fatal(err)
			}
			if running {
				cancel()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				return
			}
		}
	}
}
