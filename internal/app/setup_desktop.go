package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// DesktopSetup is the same one-repository setup exposed by the interactive CLI.
// A supplied phrase is passed in memory and saved only in the protected secret file.
type DesktopSetup struct {
	RemoteCA        string   `json:"remoteCA,omitempty"`
	RemoteProfile   string   `json:"remoteProfile,omitempty"`
	PlanName        string   `json:"planName"`
	DisplayName     string   `json:"displayName,omitempty"`
	Host            string   `json:"host"`
	Source          string   `json:"source"`
	Sources         []string `json:"sources,omitempty"`
	RepositoryType  string   `json:"repositoryType"`
	Bucket          string   `json:"bucket"`
	Region          string   `json:"region"`
	Endpoint        string   `json:"endpoint"`
	AccessKeyID     string   `json:"accessKeyId"`
	SecretAccessKey string   `json:"secretAccessKey"`
	LocalPath       string   `json:"localPath"`
	SMBShare        string   `json:"smbShare"`
	SMBUser         string   `json:"smbUser"`
	SMBPassword     string   `json:"smbPassword"`
	SMBDomain       string   `json:"smbDomain"`
	Encryption      string   `json:"encryption"`
	Phrase          string   `json:"phrase"`
	BackupInterval  string   `json:"backupInterval"`
	BackupTime      string   `json:"backupTime"`
	SkipLockedFiles *bool    `json:"skipLockedFiles,omitempty"`
	VerifyInterval  string   `json:"verifyInterval"`
	PruneInterval   string   `json:"pruneInterval"`
	RetentionDays   int      `json:"retentionDays"`
	Recover         bool     `json:"recover"`
	RecoveryKit     string   `json:"recoveryKit"`
	Prefix          string   `json:"prefix"`

	RecoveryPrivateKey  string `json:"-"`
	RecoveryFingerprint string `json:"-"`
}

func SetupDesktop(ctx context.Context, request DesktopSetup) (string, error) {
	if err := CheckDesktopSetupAccess(); err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return "", errors.New("desktop setup is unavailable on this platform")
	}
	layout, custom, err := desktopSetupLayout()
	if err != nil {
		return "", err
	}
	if request.PlanName != "" && request.PlanName != "default" {
		if _, err := readConfig(layout.config); err != nil && !PlanRemoved(layout.config) {
			if errors.Is(err, os.ErrNotExist) {
				return "", errors.New("create the first backup plan before adding another plan")
			}
			return "", fmt.Errorf("cannot read the first backup plan: %w", err)
		}
		layout, err = planLayout(layout, request.PlanName)
		if err != nil {
			return "", err
		}
		if PlanRemoved(layout.config) {
			return "", errors.New("this plan was removed; choose a different plan name")
		}
		if !request.Recover {
			if err := preparePlanIdentity(layout); err != nil {
				return "", err
			}
		}
	} else {
		if PlanRemoved(layout.config) {
			return "", errors.New("the default plan was removed; create a named plan instead")
		}
		if (runtime.GOOS == "linux" || custom) && !request.Recover {
			if err := prepareLocalIdentity(layout); err != nil {
				return "", err
			}
		}
	}
	if DesktopSetupPending(layout.config) {
		return resumeDesktopSetup(ctx, layout)
	}
	return setupDesktopWithLayout(ctx, request, layout)
}

// EstimateDesktopSources is opt-in. It never opens a repository or reads
// file contents. Use the same walker and secret exclusions as the backup.
func EstimateDesktopSources(ctx context.Context, sources []string) (int64, int64, int64, error) {
	layout, _, err := desktopSetupLayout()
	if err != nil {
		return 0, 0, 0, err
	}
	c := Config{CacheDir: layout.cache, ProtectedPaths: setupProtectedPaths(layout)}
	job := model.Job{Name: "estimate"}
	for i, source := range sources {
		job.Roots = append(job.Roots, model.Root{Name: fmt.Sprintf("source-%d", i+1), Path: source})
	}
	return engine.EstimateSelection(ctx, c.options(layout.config), job)
}

func desktopSetupLayout() (setupLayout, bool, error) {
	layout, err := installedSetupLayout()
	config := os.Getenv("SOVREL_CONFIG")
	if windowsInstalledElevatedGUI() {
		config = "" // Never let an inherited environment redirect elevated setup.
	}
	if config == "" {
		return layout, false, err
	}
	config, pathErr := filepath.Abs(config)
	if pathErr != nil {
		return setupLayout{}, true, pathErr
	}
	if err == nil && (config == layout.config || runtime.GOOS == "windows" && strings.EqualFold(config, layout.config)) {
		return layout, false, nil
	}
	bin, err := os.Executable()
	if err != nil {
		return setupLayout{}, true, err
	}
	admin := filepath.Join(filepath.Dir(config), "."+filepath.Base(config)+".sovrel")
	return setupLayout{
		admin: admin, config: config, vault: filepath.Join(admin, "vault.json"), secret: filepath.Join(admin, "secret"),
		public: filepath.Join(admin, "recovery-public.json"), cache: filepath.Join(admin, "cache"),
		kit: filepath.Join(admin, "recovery-kit"), bin: bin,
	}, true, nil
}

// CheckDesktopAgentProfile keeps the installed agent separate from configurations
// opened with SOVREL_CONFIG, which use their own CLI agent process.
func CheckDesktopAgentProfile() error {
	_, custom, err := desktopSetupLayout()
	if err != nil {
		return err
	}
	if custom {
		return errors.New("start the agent for this configuration with the Sovrel CLI. The desktop agent controls the installed profile")
	}
	return nil
}

func DesktopSetupFiles(config string) (vaultPath, secretPath, publicPath string) {
	if layout, custom, err := desktopSetupLayout(); err == nil && custom {
		if absolute, pathErr := filepath.Abs(config); pathErr == nil && absolute == layout.config {
			if _, statErr := os.Lstat(layout.admin); !errors.Is(statErr, os.ErrNotExist) {
				return layout.vault, layout.secret, layout.public
			}
		}
	}
	dir := filepath.Dir(config)
	return filepath.Join(dir, "vault.json"), filepath.Join(dir, "secret"), filepath.Join(dir, "recovery-public.json")
}

func DesktopRecoveryKit(plan string) (string, error) {
	layout, _, err := desktopSetupLayout()
	if err != nil {
		return "", err
	}
	if plan != "" && plan != "default" {
		layout, err = planLayout(layout, plan)
		if err != nil {
			return "", err
		}
	}
	return layout.kit, nil
}

func DesktopSetupPending(config string) bool {
	c, err := readConfig(config)
	return err == nil && c.LocalVault != "" && checkRegular(desktopSetupMarker(c.LocalVault)) == nil
}

func desktopSetupMarker(vaultPath string) string {
	return filepath.Join(filepath.Dir(vaultPath), "setup.pending")
}

func ResumeDesktopSetup(ctx context.Context, plan string) (string, error) {
	if err := CheckDesktopSetupAccess(); err != nil {
		return "", err
	}
	layout, _, err := desktopSetupLayout()
	if err != nil {
		return "", err
	}
	if plan != "" && plan != "default" {
		layout, err = planLayout(layout, plan)
		if err != nil {
			return "", err
		}
	}
	return resumeDesktopSetup(ctx, layout)
}

func resumeDesktopSetup(ctx context.Context, layout setupLayout) (string, error) {
	if err := checkRegular(desktopSetupMarker(layout.vault)); err != nil {
		return "", errors.New("this plan has no unfinished setup")
	}
	c, err := readConfig(layout.config)
	if err != nil {
		return "", err
	}
	s, err := store.New(ctx, c.Repository)
	if err != nil {
		return "", err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	return finishDesktopSetup(ctx, s, layout, c)
}

func finishDesktopSetup(ctx context.Context, s store.Store, layout setupLayout, c Config) (string, error) {
	v, err := vault.InitWithCipher(ctx, s, layout.vault, layout.secret, layout.public, c.SecretMode == "phrase", c.Encryption)
	if err != nil {
		return "", err
	}
	if err := saveFingerprint(layout, "repository fingerprint: "+v.Fingerprint()); err != nil {
		return "", err
	}
	if err := os.Remove(desktopSetupMarker(layout.vault)); err != nil {
		return "", err
	}
	if c.SecretMode == "phrase" {
		return fmt.Sprintf("Repository initialized. Fingerprint: %s. The phrase can recover this backup; keep %s as another method.", v.Fingerprint(), layout.kit), nil
	}
	return fmt.Sprintf("Repository initialized. Fingerprint: %s. Copy %s off this computer; this plan has no recovery phrase.", v.Fingerprint(), layout.kit), nil
}

func prepareLocalIdentity(layout setupLayout) error {
	if _, err := os.Lstat(layout.vault); err == nil {
		return nil // setupDesktopWithLayout reports the existing repository.
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, directory := range []string{layout.admin, layout.kit} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			return err
		}
		if err := privatefile.Restrict(directory, 0700); err != nil {
			return err
		}
	}
	private := filepath.Join(layout.kit, "private.json")
	public := filepath.Join(layout.kit, "public.json")
	if _, err := os.Lstat(private); errors.Is(err, os.ErrNotExist) {
		if err := vault.Keygen(private, public); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := checkRegular(private); err != nil {
		return err
	}
	if err := checkRegular(public); err != nil {
		return err
	}
	data, err := os.ReadFile(public)
	if err != nil {
		return err
	}
	if current, err := os.ReadFile(layout.public); err == nil {
		if string(current) != string(data) {
			return errors.New("installed public key differs from the offline recovery kit")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeSetupFile(layout.public, data, 0600, os.Geteuid(), os.Getegid())
}

func setupDesktopWithLayout(ctx context.Context, request DesktopSetup, layout setupLayout) (string, error) {
	if !nameOK(request.Host) {
		return "", errors.New("host name must contain only letters, numbers, dots, underscores or hyphens")
	}
	protectedPaths := setupProtectedPaths(layout)
	sources := request.Sources
	if len(sources) == 0 {
		sources = []string{request.Source}
	}
	jobs := make([]map[string]any, 0, len(sources))
	seen := make(map[string]bool, len(sources))
	for _, source := range sources {
		if !filepath.IsAbs(source) {
			return "", errors.New("choose an absolute source folder")
		}
		source = filepath.Clean(source)
		info, err := os.Stat(source)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%s is not a folder", source)
		}
		for _, protected := range protectedPaths {
			if desktopPathInside(source, protected) {
				return "", errors.New("source cannot be inside Sovrel administration or recovery data")
			}
		}
		if !seen[source] {
			jobs = append(jobs, map[string]any{"path": source})
			seen[source] = true
		}
	}
	if request.RetentionDays == 0 {
		request.RetentionDays = 30
	}
	if request.RetentionDays < 1 || request.RetentionDays > 36500 {
		return "", errors.New("retention must be between 1 and 36500 days")
	}
	if request.BackupInterval == "" {
		request.BackupInterval = "daily"
	}
	if request.BackupTime == "" {
		request.BackupTime = "02:15"
	}
	if request.VerifyInterval == "" {
		request.VerifyInterval = "7d"
	}
	if request.PruneInterval == "" {
		request.PruneInterval = "7d"
	}
	if err := validateBackupInterval(request.BackupInterval); err != nil {
		return "", err
	}
	for _, value := range []string{request.VerifyInterval, request.PruneInterval} {
		if _, err := parseScheduleInterval(value); err != nil {
			return "", err
		}
	}
	if _, err := time.Parse("15:04", request.BackupTime); err != nil {
		return "", errors.New("backup time must be HH:MM")
	}
	if request.Recover {
		if request.RecoveryKit != "" {
			if !filepath.IsAbs(request.RecoveryKit) {
				return "", errors.New("recovery kit path must be absolute")
			}
			layout.kit = filepath.Clean(request.RecoveryKit)
		}
		for _, name := range []string{layout.vault, filepath.Join(layout.kit, "private.json"), filepath.Join(layout.kit, "public.json"), filepath.Join(layout.kit, "fingerprint.txt")} {
			if err := checkRegular(name); err != nil {
				return "", fmt.Errorf("recovery kit or existing vault is incomplete: %w", err)
			}
		}
		if err := vault.CheckPublicKey(layout.vault, filepath.Join(layout.kit, "public.json")); err != nil {
			return "", err
		}
	} else if _, err := os.Lstat(layout.vault); err == nil {
		return "", errors.New("repository is already initialized; choose recovery to reconnect it")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var cipher string
	var err error
	if request.Recover {
		cipher, err = vault.LocalEncryption(layout.vault)
		if err != nil {
			return "", err
		}
	} else {
		if request.Encryption == "" {
			request.Encryption = vault.EncryptionAES
		}
		cipher, err = vault.NormalizeEncryption(request.Encryption)
		if err != nil {
			return "", err
		}
	}
	secretMode := "phrase"
	var secretContent []byte
	if !request.Recover && cipher == vault.EncryptionOff && request.Phrase == "" {
		secretMode = "file"
		secretContent = make([]byte, 32)
		if _, err := rand.Read(secretContent); err != nil {
			return "", err
		}
	} else {
		if err := vault.ValidatePassphrase([]byte(request.Phrase)); err != nil {
			return "", err
		}
		secretContent = append([]byte(request.Phrase), '\n')
	}
	defer clear(secretContent)
	required := []string{filepath.Join(layout.kit, "private.json"), filepath.Join(layout.kit, "public.json")}
	if !request.Recover {
		required = append(required, layout.public)
	}
	for _, name := range required {
		if err := checkRegular(name); err != nil {
			return "", fmt.Errorf("install Sovrel and its recovery kit first: %w", err)
		}
	}
	if err := os.MkdirAll(layout.admin, 0700); err != nil {
		return "", err
	}
	if err := privatefile.Restrict(layout.admin, 0700); err != nil {
		return "", err
	}
	prefix := request.Prefix
	if request.Recover {
		if prefix == "" && request.RepositoryType != "smb" {
			return "", errors.New("enter the original repository prefix for recovery")
		}
	} else {
		prefix = "sovrel/" + request.Host
		var suffix [6]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", err
		}
		prefix += "/" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(suffix[:])
	}
	repository, err := request.destination(prefix)
	if err != nil {
		return "", err
	}
	if err := checkDesktopSourceDestination(repository, seen); err != nil {
		return "", err
	}
	protected := protectedPaths
	config := map[string]any{
		"host": request.Host, "repository": repository, "cache_dir": layout.cache,
		"local_vault": layout.vault, "secret_file": layout.secret, "secret_mode": secretMode,
		"recovery_public_key": layout.public, "protected_paths": protected,
		"backup_interval": request.BackupInterval, "backup_time": request.BackupTime,
		"verify_interval": request.VerifyInterval, "prune_interval": request.PruneInterval,
		"verify_days": 30, "retention_days": request.RetentionDays, "compression": "auto", "encryption": cipher,
		"backups": jobs,
	}
	if request.SkipLockedFiles != nil && !*request.SkipLockedFiles {
		config["skip_locked_files"] = false
	}
	if repository.LocalPath != "" {
		config["protected_paths"] = append(protected, repository.LocalPath)
	}
	encoded, err := yaml.Marshal(config)
	if err != nil {
		return "", err
	}
	uid, gid, err := setupIdentity(layout)
	if err != nil {
		return "", err
	}
	s, err := store.New(ctx, repository)
	if err != nil {
		return "", err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	if request.Recover {
		fingerprintData, err := os.ReadFile(filepath.Join(layout.kit, "fingerprint.txt"))
		if err != nil {
			return "", err
		}
		fingerprint := strings.TrimSpace(string(fingerprintData))
		if err := vault.CheckRecoverySource(ctx, s, layout.vault, filepath.Join(layout.kit, "public.json"), fingerprint); err != nil {
			return "", fmt.Errorf("existing local and remote repositories do not match: %w", err)
		}
		if _, err := vault.Recover(ctx, s, filepath.Join(layout.kit, "private.json"), fingerprint); err != nil {
			return "", fmt.Errorf("existing remote repository could not be verified: %w", err)
		}
		publicData, err := os.ReadFile(filepath.Join(layout.kit, "public.json"))
		if err != nil {
			return "", err
		}
		if err := writeSetupFile(layout.public, publicData, 0600, uid, gid); err != nil {
			return "", err
		}
	}
	if err := writeSetupFile(layout.secret, secretContent, 0600, uid, gid); err != nil {
		return "", err
	}
	if err := writeSetupFile(layout.config, encoded, 0600, uid, gid); err != nil {
		return "", err
	}
	savedConfig, err := readConfig(layout.config)
	if err != nil {
		return "", err
	}
	if name := strings.TrimSpace(request.DisplayName); name != "" && len(name) <= 1024 && !strings.ContainsAny(name, "\x00\r\n") {
		if err := writeSetupFile(filepath.Join(filepath.Dir(layout.vault), "display-name"), []byte(name+"\n"), 0600, uid, gid); err != nil {
			return "", err
		}
	}
	if request.Recover {
		fingerprintData, err := os.ReadFile(filepath.Join(layout.kit, "fingerprint.txt"))
		if err != nil {
			return "", err
		}
		rebound, err := vault.RebindLocal(ctx, s, layout.vault, layout.secret, filepath.Join(layout.kit, "private.json"), layout.public, strings.TrimSpace(string(fingerprintData)))
		if err != nil {
			return "", fmt.Errorf("local vault recovery failed: %w", err)
		}
		return fmt.Sprintf("Existing repository recovered. Fingerprint: %s.", rebound.Fingerprint()), nil
	}
	if err := writeSetupFile(desktopSetupMarker(layout.vault), []byte("Sovrel desktop setup\n"), 0600, uid, gid); err != nil {
		return "", err
	}
	return finishDesktopSetup(ctx, s, layout, savedConfig)
}
