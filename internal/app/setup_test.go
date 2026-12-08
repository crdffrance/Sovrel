package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitWizardWritesCompleteProtectedConfig(t *testing.T) {
	dir := t.TempDir()
	admin := filepath.Join(dir, "admin")
	source := filepath.Join(dir, "source")
	for _, path := range []string{admin, source} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "fake-sovrel")
	stub := "#!/bin/sh\nprintf 'INFO[0000] Initializing repository...\\n' >&2\nprintf 'repository fingerprint: %s\\n' 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'\n"
	if err := os.WriteFile(bin, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	layout := setupLayout{
		admin: admin, config: filepath.Join(admin, "config.yaml"), vault: filepath.Join(admin, "vault.json"),
		secret: filepath.Join(admin, "secret"), public: filepath.Join(admin, "public.json"),
		cache: filepath.Join(admin, "cache"), kit: filepath.Join(dir, "recovery-kit"), bin: bin,
	}
	if err := os.WriteFile(layout.secret, make([]byte, 32), 0600); err != nil {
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
		"s3", "test-host", "bucket", "eu-central-1", "https://s3.example.test", "sovrel/test-host",
		"y", "ACCESS", "SECRET", "", source, "documents", "45", "03:30", "14", "off", "", "y",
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
	if c.Repository.AccessKeyID != "ACCESS" || c.Repository.SecretAccessKey != "SECRET" || !c.Repository.PathStyle || c.VerifyDays != 14 || c.BackupTime != "03:30" || c.Compression != "off" {
		t.Fatalf("wizard values not saved: %+v", c)
	}
	if len(c.ProtectedPaths) != 2 || c.ProtectedPaths[1] != layout.kit {
		t.Fatalf("recovery kit was not protected: %v", c.ProtectedPaths)
	}
	if info, err := os.Stat(layout.config); err != nil || info.Mode().Perm() != 0600 {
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
	if err := os.WriteFile(secret, make([]byte, 32), 0600); err != nil {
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
	bin := filepath.Join(dir, "fake-sovrel")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'repository fingerprint: "+strings.Repeat("a", 64)+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	layout := setupLayout{
		admin: admin, config: filepath.Join(admin, "config.yaml"), vault: filepath.Join(admin, "vault.json"),
		secret: filepath.Join(admin, "secret"), public: filepath.Join(admin, "public.json"),
		cache: filepath.Join(admin, "cache"), kit: filepath.Join(dir, "kit"),
		localRepo: filepath.Join(dir, "repository"), bin: bin,
	}
	if err := os.WriteFile(layout.secret, make([]byte, 32), 0600); err != nil {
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
		"local", "test-host", "", source, "", "", "", "", "", "phrase", phrase, phrase, "y",
	}, "\n") + "\n"
	var output strings.Builder
	if err := runSetupWithLayout(context.Background(), strings.NewReader(answers), &output, layout); err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(layout.config)
	if err != nil || config.SecretMode != "phrase" {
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
