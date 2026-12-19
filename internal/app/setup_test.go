package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func TestSetupPreservesCredentialBytes(t *testing.T) {
	for _, ending := range []string{"\n", "\r\n"} {
		for _, value := range []string{"  " + strings.Repeat("界", 24) + " ", strings.Repeat("é", 2048)} {
			p := setupPrompt{in: bufio.NewReader(strings.NewReader("yes" + ending + strings.Repeat(value+ending, 2))), out: io.Discard}
			if got, err := p.ask("label", ""); err != nil || got != "yes" {
				t.Fatalf("unexpected answer %q, %v", got, err)
			}
			if got, err := p.passphrase(); err != nil || string(got) != value {
				t.Fatalf("secret changed during input, %v", err)
			}
		}
	}
	for _, value := range []string{strings.Repeat("é", 2049), "embedded\rcarriage return", "invalid\x00answer"} {
		p := setupPrompt{in: bufio.NewReader(strings.NewReader(value + "\r\n")), out: io.Discard}
		if _, err := p.secret("password"); err == nil {
			t.Fatal("invalid secret accepted")
		}
	}
}

func TestInitWizardWritesCompleteProtectedConfig(t *testing.T) {
	dir := t.TempDir()
	admin := filepath.Join(dir, "admin")
	source := filepath.Join(dir, "source")
	for _, path := range []string{admin, source} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	bin := wizardTestExecutable(t)
	layout := setupLayout{
		admin: admin, config: filepath.Join(admin, "config.yaml"), vault: filepath.Join(admin, "vault.json"),
		secret: filepath.Join(admin, "secret"), public: filepath.Join(admin, "public.json"),
		cache: filepath.Join(admin, "cache"), kit: filepath.Join(dir, "recovery-kit"), bin: bin,
	}
	if err := writePrivateFixture(layout.secret, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.public, []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(layout.kit, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"private.json": "private", "public.json": "public"} {
		if err := os.WriteFile(filepath.Join(layout.kit, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	answers := strings.Join([]string{
		"s3", "test-host", "bucket", "eu-central-1", "https://s3.example.test", "",
		"y", "ACCESS", "SECRET", "", source, "documents", "45", "03:30",
		"", "", "", "14", "off", "xchacha20-poly1305", "", "y",
	}, "\n") + "\n"
	var output strings.Builder
	if err := runSetupWithLayout(context.Background(), strings.NewReader(answers), &output, layout); err != nil {
		t.Fatal(err)
	}
	if fingerprint, err := os.ReadFile(filepath.Join(layout.kit, "fingerprint.txt")); err != nil || strings.TrimSpace(string(fingerprint)) != strings.Repeat("a", 64) {
		t.Fatalf("setup did not save the recovery fingerprint: %v", err)
	}
	if strings.Contains(output.String(), "SECRET") || strings.Contains(output.String(), "ACCESS") {
		t.Fatal("wizard echoed credentials")
	}
	c, err := readConfig(layout.config)
	if err != nil {
		t.Fatal(err)
	}
	if c.Repository.AccessKeyID != "ACCESS" || c.Repository.SecretAccessKey != "SECRET" || !c.Repository.PathStyle || c.VerifyDays != 14 || c.BackupTime != "03:30" || c.Compression != "off" || c.Encryption != vault.EncryptionXChaCha || !strings.HasPrefix(c.Repository.Prefix, "sovrel/test-host/") {
		t.Fatalf("wizard values not saved: %+v", c)
	}
	if len(c.ProtectedPaths) != 2 || c.ProtectedPaths[1] != layout.kit {
		t.Fatalf("recovery kit was not protected: %v", c.ProtectedPaths)
	}
	if info, err := os.Stat(layout.config); err != nil || !fixturePermissions(layout.config, info, 0600) {
		t.Fatalf("config permissions: %v", err)
	}
	encoded, err := os.ReadFile(layout.config)
	if err != nil || !strings.Contains(string(encoded), "path: "+source) || strings.Contains(string(encoded), "roots:") {
		t.Fatalf("wizard did not write the concise file syntax: %v", err)
	}
}

func TestWizardKeepsUnreadableExistingConfigWithoutConsent(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	original := []byte("not: [valid\n")
	if err := os.WriteFile(config, original, 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "secret")
	if err := writePrivateFixture(secret, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(dir, "public")
	if err := os.WriteFile(public, []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	layout := setupLayout{admin: dir, config: config, vault: filepath.Join(dir, "vault"), secret: secret, public: public}
	var output strings.Builder
	if err := runSetupWithLayout(context.Background(), strings.NewReader("n\n"), &output, layout); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(config)
	if err != nil || string(current) != string(original) || !strings.Contains(output.String(), "Setup cancelled") {
		t.Fatalf("existing config was changed: %q, %v", current, err)
	}
}

func TestInitWizardCanInstallReadablePhrase(t *testing.T) {
	dir := t.TempDir()
	admin := filepath.Join(dir, "admin")
	source := filepath.Join(dir, "source")
	for _, path := range []string{admin, source} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	bin := wizardTestExecutable(t)
	layout := setupLayout{
		admin: admin, config: filepath.Join(admin, "config.yaml"), vault: filepath.Join(admin, "vault.json"),
		secret: filepath.Join(admin, "secret"), public: filepath.Join(admin, "public.json"),
		cache: filepath.Join(admin, "cache"), kit: filepath.Join(dir, "kit"),
		localRepo: filepath.Join(dir, "repository"), bin: bin,
	}
	if err := writePrivateFixture(layout.secret, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.public, []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(layout.kit, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"private.json": "private", "public.json": "public"} {
		if err := os.WriteFile(filepath.Join(layout.kit, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	phrase := "A memorable phrase with at least twenty four characters"
	answers := strings.Join([]string{
		"local", "test-host", "", source, "", "", "",
		"", "", "", "", "", "off", "phrase", phrase, phrase, "y",
	}, "\n") + "\n"
	var output strings.Builder
	if err := runSetupWithLayout(context.Background(), strings.NewReader(answers), &output, layout); err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(layout.config)
	if err != nil || config.SecretMode != "phrase" || config.Encryption != "off" {
		t.Fatalf("phrase mode not configured: %v", err)
	}
	secret, err := os.ReadFile(layout.secret)
	if err != nil || string(secret) != phrase+"\n" {
		t.Fatal("phrase was not saved in the secret file")
	}
	if strings.Contains(output.String(), phrase) {
		t.Fatal("phrase echoed to output")
	}
}

func TestRecoveryWizardRestoresMissingLocalFiles(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	admin := filepath.Join(dir, "admin")
	kit := filepath.Join(dir, "kit")
	source := filepath.Join(dir, "source")
	for _, path := range []string{admin, kit, source} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "before.txt"), []byte("old snapshot content"), 0600); err != nil {
		t.Fatal(err)
	}
	layout := setupLayout{
		admin: admin, config: filepath.Join(admin, "config.yaml"), vault: filepath.Join(admin, "vault.json"),
		secret: filepath.Join(admin, "secret"), public: filepath.Join(admin, "public.json"),
		cache: filepath.Join(admin, "cache"), kit: kit, localRepo: filepath.Join(dir, "repo"),
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.secret, secret, 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(layout.secret, 0600); err != nil {
		t.Fatal(err)
	}
	if err := vault.Keygen(filepath.Join(kit, "private.json"), filepath.Join(kit, "public.json")); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(ctx, store.Config{LocalPath: layout.localRepo})
	if err != nil {
		t.Fatal(err)
	}
	defer s.(interface{ Close() error }).Close()
	before, err := vault.Init(ctx, s, layout.vault, layout.secret, filepath.Join(kit, "public.json"), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, []string{"key-check", "--vault", layout.vault, "--public", filepath.Join(kit, "public.json")}, io.Discard, io.Discard); err != nil {
		t.Fatalf("installer key check failed: %v", err)
	}
	old, err := before.Seal("test/snapshot", []byte("old backup"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "fingerprint.txt"), []byte(before.Fingerprint()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	initialConfig := fmt.Sprintf("host: test-host\nrepository: {local_path: %q}\ncache_dir: %q\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\nbackups:\n  - name: documents\n    path: %q\n", layout.localRepo, layout.cache, layout.vault, layout.secret, layout.public, source)
	if err := os.WriteFile(layout.config, []byte(initialConfig), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Restrict(layout.config, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, []string{"--config", layout.config, "backup", "--all"}, io.Discard, io.Discard); err != nil {
		t.Fatalf("backup before loss: %v", err)
	}
	if err := os.Remove(layout.config); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(layout.secret); err != nil {
		t.Fatal(err)
	}
	phrase := "A new readable phrase for this recovered repository"
	answers := strings.Join([]string{
		"local", "test-host", "", source, "", "", "",
		"", "", "", "", "", phrase, phrase, "y",
	}, "\n") + "\n"
	var output strings.Builder
	if err := runSetupMode(ctx, strings.NewReader(answers), &output, layout, true); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), phrase) {
		t.Fatal("recovery assistant echoed phrase")
	}
	c, err := readConfig(layout.config)
	if err != nil || c.SecretMode != "phrase" {
		t.Fatalf("recovery config not written: %v", err)
	}
	after, err := vault.Load(layout.vault, layout.secret)
	if err != nil || after.Fingerprint() != before.Fingerprint() {
		t.Fatalf("recovered identity changed: %v", err)
	}
	plaintext, err := after.Open("test/snapshot", old)
	if err != nil || string(plaintext) != "old backup" {
		t.Fatalf("old backup unreadable: %v", err)
	}
	if err := vault.Validate(ctx, s, after); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, []string{"--config", layout.config, "restore", "latest", "--to", filepath.Join(dir, "restore")}, io.Discard, io.Discard); err != nil {
		t.Fatalf("restore after recovery: %v", err)
	}
	restored, err := os.ReadFile(filepath.Join(dir, "restore", "source", "before.txt"))
	if err != nil || string(restored) != "old snapshot content" {
		t.Fatalf("old snapshot not restored: %v", err)
	}
	if _, err := os.Stat(layout.public); err != nil {
		t.Fatal("public key was not restored")
	}
}

// Reuse the native test binary instead of requiring a Unix shell on Windows.
func wizardTestExecutable(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOVREL_TEST_INIT_CHILD", "1")
	return bin
}
func TestMain(m *testing.M) {
	if usage := os.Getenv("SOVREL_TEST_UNINSTALL_USAGE"); usage != "" && len(os.Args) == 2 && os.Args[1] == "--help" {
		fmt.Println(usage)
		return
	}
	if os.Getenv("SOVREL_TEST_INIT_CHILD") == "1" && len(os.Args) == 4 && os.Args[1] == "--config" && os.Args[3] == "init" {
		fmt.Fprintln(os.Stderr, "INFO[0000] Initializing repository...")
		fmt.Println("repository fingerprint:", strings.Repeat("a", 64))
		return
	}
	os.Exit(m.Run())
}
