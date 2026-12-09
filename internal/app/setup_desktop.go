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
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// DesktopSetup is the same one-repository setup exposed by the interactive CLI.
// The phrase is passed in memory and saved only in the protected secret file.
type DesktopSetup struct {
	PlanName        string `json:"planName"`
	Host            string `json:"host"`
	Source          string `json:"source"`
	RepositoryType  string `json:"repositoryType"`
	Bucket          string `json:"bucket"`
	Region          string `json:"region"`
	Endpoint        string `json:"endpoint"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	LocalPath       string `json:"localPath"`
	SMBShare        string `json:"smbShare"`
	SMBUser         string `json:"smbUser"`
	SMBPassword     string `json:"smbPassword"`
	SMBDomain       string `json:"smbDomain"`
	Encryption      string `json:"encryption"`
	Phrase          string `json:"phrase"`
	BackupInterval  string `json:"backupInterval"`
	BackupTime      string `json:"backupTime"`
	VerifyInterval  string `json:"verifyInterval"`
	PruneInterval   string `json:"pruneInterval"`
	RetentionDays   int    `json:"retentionDays"`
	Recover         bool   `json:"recover"`
	RecoveryKit     string `json:"recoveryKit"`
	Prefix          string `json:"prefix"`
}

func SetupDesktop(ctx context.Context, request DesktopSetup) (string, error) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return "", errors.New("desktop setup is unavailable on this platform")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return "", err
	}
	if request.PlanName != "" && request.PlanName != "default" {
		if _, err := readConfig(layout.config); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", errors.New("create the first backup plan before adding another plan")
			}
			return "", fmt.Errorf("cannot read the first backup plan: %w", err)
		}
		layout, err = planLayout(layout, request.PlanName)
		if err != nil {
			return "", err
		}
		if !request.Recover {
			if err := preparePlanIdentity(layout); err != nil {
				return "", err
			}
		}
	} else if runtime.GOOS == "linux" && !request.Recover {
		if err := prepareLinuxDesktopIdentity(layout); err != nil {
			return "", err
		}
	}
	return setupDesktopWithLayout(ctx, request, layout)
}

func prepareLinuxDesktopIdentity(layout setupLayout) error {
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
	if !filepath.IsAbs(request.Source) {
		return "", errors.New("source must be an absolute path")
	}
	request.Source = filepath.Clean(request.Source)
	info, err := os.Stat(request.Source)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("source must be a directory")
	}
	protectedPaths := setupProtectedPaths(layout)
	for _, protected := range protectedPaths {
		if request.Source == protected || strings.HasPrefix(request.Source, protected+string(filepath.Separator)) {
			return "", errors.New("source cannot be inside Sovrel administration or recovery data")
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
	phrase := []byte(request.Phrase)
	defer clear(phrase)
	if len(phrase) < 24 || len(phrase) > 4096 || strings.ContainsAny(request.Phrase, "\x00\r\n") {
		return "", errors.New("secret phrase must contain 24 to 4096 characters on one line")
	}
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
		if prefix == "" {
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
	repository := store.Config{Prefix: prefix}
	switch request.RepositoryType {
	case "s3":
		if request.Bucket == "" || request.Region == "" || request.AccessKeyID == "" || request.SecretAccessKey == "" {
			return "", errors.New("S3 bucket, region and credentials are required")
		}
		if request.Endpoint != "" && !strings.HasPrefix(request.Endpoint, "https://") {
			return "", errors.New("S3 endpoint must use HTTPS")
		}
		repository.Bucket, repository.Region, repository.Endpoint = request.Bucket, request.Region, request.Endpoint
		repository.AccessKeyID, repository.SecretAccessKey = request.AccessKeyID, request.SecretAccessKey
		repository.PathStyle = request.Endpoint != ""
	case "local":
		if !filepath.IsAbs(request.LocalPath) {
			return "", errors.New("local repository path must be absolute")
		}
		repository.LocalPath = filepath.Clean(request.LocalPath)
		if request.Source == repository.LocalPath || strings.HasPrefix(request.Source, repository.LocalPath+string(filepath.Separator)) || strings.HasPrefix(repository.LocalPath, request.Source+string(filepath.Separator)) {
			return "", errors.New("source and local repository must be separate directories")
		}
	case "smb":
		if request.SMBShare == "" || request.SMBUser == "" || request.SMBPassword == "" {
			return "", errors.New("SMB share, username and password are required")
		}
		repository.SMB = &store.SMBConfig{Share: request.SMBShare, Username: request.SMBUser, Password: request.SMBPassword, Domain: request.SMBDomain}
	default:
		return "", errors.New("choose S3, local, or SMB repository")
	}
	protected := protectedPaths
	config := map[string]any{
		"host": request.Host, "repository": repository, "cache_dir": layout.cache,
		"local_vault": layout.vault, "secret_file": layout.secret, "secret_mode": "phrase",
		"recovery_public_key": layout.public, "protected_paths": protected,
		"backup_interval": request.BackupInterval, "backup_time": request.BackupTime,
		"verify_interval": request.VerifyInterval, "prune_interval": request.PruneInterval,
		"verify_days": 30, "retention_days": request.RetentionDays, "compression": "auto", "encryption": cipher,
		"backups": []map[string]any{{"path": request.Source}},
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
	if err := writeSetupFile(layout.secret, append(append([]byte(nil), phrase...), '\n'), 0600, uid, gid); err != nil {
		return "", err
	}
	if err := writeSetupFile(layout.config, encoded, 0600, uid, gid); err != nil {
		return "", err
	}
	if _, err := readConfig(layout.config); err != nil {
		return "", err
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
	v, err := vault.InitWithCipher(ctx, s, layout.vault, layout.secret, layout.public, true, cipher)
	if err != nil {
		return "", err
	}
	if err := saveFingerprint(layout, "repository fingerprint: "+v.Fingerprint()); err != nil {
		return "", err
	}
	return fmt.Sprintf("Repository initialized. Fingerprint: %s. Copy %s off this computer.", v.Fingerprint(), layout.kit), nil
}
