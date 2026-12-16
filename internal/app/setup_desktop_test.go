package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

func TestDesktopShortUnicodeSecretDoesNotWriteProfile(t *testing.T) {
	root := t.TempDir()
	layout := setupLayout{admin: root, config: filepath.Join(root, "config.yaml"), vault: filepath.Join(root, "vault.json"), secret: filepath.Join(root, "secret")}
	req := DesktopSetup{Host: "test", Source: t.TempDir(), RepositoryType: "local", LocalPath: filepath.Join(root, "repo"), Phrase: strings.Repeat("é", 12)}
	if _, err := setupDesktopWithLayout(t.Context(), req, layout); err == nil || !strings.Contains(err.Error(), "24 characters") {
		t.Fatalf("wrong setup validation: %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("invalid input wrote local state: %v, %v", entries, err)
	}
	if err := vault.ValidatePassphrase([]byte(strings.Repeat("界", 24))); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopSetupLocalBackupRestore(t *testing.T) {
	root := t.TempDir()
	admin := filepath.Join(root, "admin")
	kit := filepath.Join(root, "kit")
	source := filepath.Join(root, "source")
	for _, dir := range []string{admin, kit, source} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "sample.txt"), []byte("Sovrel desktop backup test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	layout := setupLayout{admin: admin, config: filepath.Join(admin, "config.yaml"), vault: filepath.Join(admin, "vault.json"), secret: filepath.Join(admin, "secret"), public: filepath.Join(admin, "recovery-public.json"), cache: filepath.Join(admin, "cache"), kit: kit}
	if err := vault.Keygen(filepath.Join(kit, "private.json"), filepath.Join(kit, "public.json")); err != nil {
		t.Fatal(err)
	}
	public, err := os.ReadFile(filepath.Join(kit, "public.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.public, public, 0600); err != nil {
		t.Fatal(err)
	}
	message, err := setupDesktopWithLayout(context.Background(), DesktopSetup{Host: "desktop-test", Source: source, RepositoryType: "local", LocalPath: filepath.Join(root, "repository"), Encryption: "aes-256-gcm", Phrase: "A long memorable phrase for this test", RetentionDays: 30}, layout)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, "Fingerprint:") {
		t.Fatalf("missing fingerprint: %s", message)
	}
	configured, err := readConfig(layout.config)
	if err != nil {
		t.Fatal(err)
	}
	// An interrupted envelope upload can leave the binding and phrase on disk.
	// Resume must publish the same repository identity using the same prefix.
	header := filepath.Join(configured.Repository.LocalPath, filepath.FromSlash(configured.Repository.Prefix), "repo", "recovery-v1")
	originalHeader, err := os.ReadFile(header)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(header); err != nil {
		t.Fatal(err)
	}
	// Simulate failure before either recovery envelope reached the destination.
	if err := os.Remove(filepath.Join(configured.Repository.LocalPath, filepath.FromSlash(configured.Repository.Prefix), "repo", "phrase-recovery-v1")); err != nil {
		t.Fatal(err)
	}
	if err := writeSetupFile(desktopSetupMarker(layout.vault), []byte("Sovrel desktop setup\n"), 0600, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatal(err)
	}
	if !DesktopSetupPending(layout.config) {
		t.Fatal("an interrupted setup was not detected")
	}
	if _, err := resumeDesktopSetup(t.Context(), layout); err != nil {
		t.Fatalf("resume setup: %v", err)
	}
	if restoredHeader, err := os.ReadFile(header); err != nil || !bytes.Equal(restoredHeader, originalHeader) || DesktopSetupPending(layout.config) {
		t.Fatalf("setup did not publish the same recovery envelope: %v", err)
	}
	for _, args := range [][]string{{"backup", "--all"}, {"verify", "--full"}, {"restore", "latest", "--to", filepath.Join(root, "restored")}} {
		command := append([]string{"--config", layout.config}, args...)
		var out, log bytes.Buffer
		if err := Run(context.Background(), command, &out, &log); err != nil {
			t.Fatalf("%v: %v\n%s\n%s", args, err, out.String(), log.String())
		}
	}
	if err := os.Remove(filepath.Join(configured.Repository.LocalPath, filepath.FromSlash(configured.Repository.Prefix), "repo", "phrase-recovery-v1")); err != nil {
		t.Fatal(err)
	}
	var enrollmentOut, enrollmentLog bytes.Buffer
	if err := Run(t.Context(), []string{"--config", layout.config, "recovery", "enable-phrase"}, &enrollmentOut, &enrollmentLog); err != nil || !strings.Contains(enrollmentOut.String(), "ready") {
		t.Fatalf("enroll old repository without another backup: %v, output=%s, log=%s", err, enrollmentOut.String(), enrollmentLog.String())
	}
	session, points, err := OpenDesktopRecoverySession(t.Context(), DesktopSetup{
		RepositoryType: "local", LocalPath: configured.Repository.LocalPath,
		Prefix: configured.Repository.Prefix, Phrase: "A long memorable phrase for this test",
		RecoveryKit: filepath.Join(root, "missing-kit"),
	})
	if err != nil || len(points) != 1 || session.Recovery.Phrase != "" || session.UnlockedVault == nil {
		t.Fatalf("phrase-only desktop recovery session: points=%d, error=%v", len(points), err)
	}
	if _, err := session.Entries(t.Context(), points[0].ID); err != nil {
		t.Fatalf("reopen restore point without retaining phrase: %v", err)
	}
	if err := os.Rename(layout.vault, layout.vault+".saved"); err != nil {
		t.Fatal(err)
	}
	var offlineOut, offlineLog bytes.Buffer
	if err := Run(t.Context(), []string{"--config", layout.config, "--phrase-file", layout.secret, "snapshots"}, &offlineOut, &offlineLog); err != nil || !strings.Contains(offlineOut.String(), points[0].ID) {
		t.Fatalf("CLI phrase-only recovery: %v, output=%s, log=%s", err, offlineOut.String(), offlineLog.String())
	}
	if err := Run(t.Context(), []string{"--config", layout.config, "--phrase-file", layout.secret, "restore", points[0].ID, "--to", filepath.Join(root, "restored-by-phrase")}, &offlineOut, &offlineLog); err != nil {
		t.Fatalf("restore old snapshot with only the phrase: %v, log=%s", err, offlineLog.String())
	}
	if recovered, err := os.ReadFile(filepath.Join(root, "restored-by-phrase", "source", "sample.txt")); err != nil || string(recovered) != "Sovrel desktop backup test\n" {
		t.Fatalf("phrase-only restored file: %q, %v", recovered, err)
	}
	if err := os.Rename(layout.vault+".saved", layout.vault); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(filepath.Join(root, "restored", "source", "sample.txt"))
	if err != nil || string(restored) != "Sovrel desktop backup test\n" {
		t.Fatalf("restored content: %q, %v", restored, err)
	}
	defaults := filepath.Join(admin, "db.cnf")
	if err := os.WriteFile(defaults, []byte("[client]\nuser=test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(defaults, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runDatabase(layout.config, []string{"add", "--engine", "mariadb", "--database", "testdb", "--defaults-file", defaults, "test-sql"}, &output, &output); err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(layout.config)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Jobs) != 2 || config.Jobs[1].Database == nil || config.Jobs[1].Database.DefaultsFile != defaults {
		t.Fatalf("database job not saved: %+v", config.Jobs)
	}
	if err := runDatabase(layout.config, []string{"remove", "test-sql"}, &output, &output); err != nil {
		t.Fatal(err)
	}
	config, err = readConfig(layout.config)
	if err != nil || len(config.Jobs) != 1 {
		t.Fatalf("database removal: %v, %+v", err, config.Jobs)
	}
	for _, name := range []string{layout.config, layout.secret, layout.public} {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	recovery := DesktopSetup{Host: "desktop-test", Source: source, RepositoryType: "local", LocalPath: config.Repository.LocalPath, Prefix: config.Repository.Prefix, Recover: true, Phrase: "A different readable phrase for the recovered vault", RetentionDays: 30}
	wrong := recovery
	wrong.Prefix += "-wrong"
	if _, err := setupDesktopWithLayout(context.Background(), wrong, layout); err == nil {
		t.Fatal("accepted a different repository during desktop recovery")
	}
	if _, err := os.Stat(layout.secret); !os.IsNotExist(err) {
		t.Fatalf("failed recovery changed the secret: %v", err)
	}
	message, err = setupDesktopWithLayout(context.Background(), recovery, layout)
	if err != nil || !strings.Contains(message, "Existing repository recovered") {
		t.Fatalf("desktop recovery: %s, %v", message, err)
	}
	var out, log bytes.Buffer
	if err := Run(context.Background(), []string{"--config", layout.config, "restore", "latest", "--to", filepath.Join(root, "recovered")}, &out, &log); err != nil {
		t.Fatalf("restore after desktop recovery: %v\n%s", err, log.String())
	}
	if got, err := os.ReadFile(filepath.Join(root, "recovered", "source", "sample.txt")); err != nil || string(got) != "Sovrel desktop backup test\n" {
		t.Fatalf("recovered desktop file: %q, %v", got, err)
	}
}

func TestDesktopUnencryptedSetupResumesWithGeneratedSecret(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SOVREL_CONFIG", filepath.Join(root, "config.yaml"))
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	request := DesktopSetup{
		Host: "desktop-plain", Source: source, RepositoryType: "local",
		LocalPath: filepath.Join(root, "repo"), Encryption: vault.EncryptionOff,
	}
	if _, err := SetupDesktop(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	layout, _, err := desktopSetupLayout()
	if err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(layout.config)
	if err != nil || c.SecretMode != "file" || c.Encryption != vault.EncryptionOff {
		t.Fatalf("expected an unencrypted repository with a local key: %s, %s, %v", c.Encryption, c.SecretMode, err)
	}
	before, err := vault.Load(layout.vault, layout.secret)
	if err != nil {
		t.Fatal(err)
	}
	header := filepath.Join(c.Repository.LocalPath, filepath.FromSlash(c.Repository.Prefix), "repo", "recovery-v1")
	if err := os.Remove(header); err != nil {
		t.Fatal(err)
	}
	if err := writeSetupFile(desktopSetupMarker(layout.vault), []byte("Sovrel desktop setup\n"), 0600, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatal(err)
	}
	if _, err := ResumeDesktopSetup(t.Context(), "default"); err != nil {
		t.Fatalf("resume setup without a phrase: %v", err)
	}
	after, err := vault.Load(layout.vault, layout.secret)
	if err != nil || after.Fingerprint() != before.Fingerprint() || DesktopSetupPending(layout.config) {
		t.Fatalf("retry did not preserve the original repository identity: %v", err)
	}
}
