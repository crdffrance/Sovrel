package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	ds "github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/capture"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/sqlbackup"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type Config struct {
	consoleNotBefore    time.Time             // local guard for changes to the backup cadence
	AutoRepair          bool                  `yaml:"auto_repair,omitempty"`
	CheckRecoveryPhrase bool                  `yaml:"check_recovery_phrase,omitempty"`
	Alerts              *AlertSettings        `yaml:"alerts,omitempty"`
	CleanupPaused       bool                  `yaml:"cleanup_paused,omitempty"`
	PauseOnBattery      bool                  `yaml:"pause_on_battery,omitempty"`
	RateHours           string                `yaml:"transfer_hours,omitempty"`
	PauseUntil          time.Time             `yaml:"pause_until,omitempty"`
	OnReconnect         bool                  `yaml:"backup_on_reconnect,omitempty"`
	WatchPaths          []string              `yaml:"watch_paths,omitempty"`
	WatchChanges        bool                  `yaml:"watch_changes,omitempty"`
	QuietBackup         bool                  `yaml:"quiet_backup,omitempty"`
	Adaptive            bool                  `yaml:"adaptive_workers,omitempty"`
	RateMiB             int                   `yaml:"transfer_mib_per_second,omitempty"`
	ReviewedChanges     []string              `yaml:"reviewed_changes,omitempty"`
	ExtendedMetadata    bool                  `yaml:"extended_metadata,omitempty"`
	RestoreDrill        string                `yaml:"restore_drill,omitempty"`
	ProtectedPaths      []string              `yaml:"protected_paths"`
	Host                string                `yaml:"host"`
	Repository          store.Config          `yaml:"repository"`
	Replica             *store.Config         `yaml:"replica"`
	SQLExportLock       string                `yaml:"sql_export_lock,omitempty"`
	CacheDir            string                `yaml:"cache_dir"`
	LocalVault          string                `yaml:"local_vault"`
	SecretFile          string                `yaml:"secret_file"`
	SecretMode          string                `yaml:"secret_mode"`
	PublicKey           string                `yaml:"recovery_public_key"`
	VerifyDays          int                   `yaml:"verify_days"`
	BackupTime          string                `yaml:"backup_time"`
	BackupInterval      string                `yaml:"backup_interval"`
	ProtectionMaxAge    string                `yaml:"protection_max_age,omitempty"`
	VerifyInterval      string                `yaml:"verify_interval"`
	PruneInterval       string                `yaml:"prune_interval"`
	Encryption          string                `yaml:"encryption"`
	RetentionDays       int                   `yaml:"retention_days"`
	Retention           *maint.RetentionTiers `yaml:"retention,omitempty"`
	PinnedSnapshots     []string              `yaml:"pinned_snapshots,omitempty"`
	LegacyRetention     map[string]int        `yaml:"legacy_retention"`
	Compression         string                `yaml:"compression"`
	SourceSnapshots     string                `yaml:"source_snapshots"`
	SkipLockedFiles     *bool                 `yaml:"skip_locked_files,omitempty"`
	Jobs                []model.Job           `yaml:"backups"`

	encryptionDefaulted bool
}

func generatedBackupName(source string) string {
	clean := filepath.Clean(source)
	sum := sha256.Sum256([]byte(clean))
	return "fs-" + defaultSourceName(clean) + "-" + hex.EncodeToString(sum[:4])
}

func nameOK(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-", r) {
			return false
		}
	}
	return true
}

func readConfig(path string) (Config, error) {
	var c Config
	if err := checkPrivilegedConfigFile(path); err != nil {
		return c, err
	}
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	if err = d.Decode(&c); err != nil {
		return c, err
	}
	var next any
	if err = d.Decode(&next); !errors.Is(err, io.EOF) {
		return c, errors.New("expected exactly one YAML configuration document")
	}
	if c.Host == "" {
		c.Host, err = os.Hostname()
		if err != nil {
			return c, err
		}
	}
	if !nameOK(c.Host) {
		return c, errors.New("invalid host identifier")
	}
	if (c.Repository.AccessKeyID == "") != (c.Repository.SecretAccessKey == "") ||
		(c.Repository.SessionToken != "" && c.Repository.AccessKeyID == "") {
		return c, errors.New("repository access_key_id and secret_access_key must be set together; session_token requires both")
	}
	if c.Repository.LocalPath != "" && c.Repository.AccessKeyID != "" {
		return c, errors.New("local repository cannot use S3 credentials")
	}
	if c.Repository.SMB != nil {
		if c.Repository.LocalPath != "" || c.Repository.Bucket != "" || c.Repository.Endpoint != "" || c.Repository.AccessKeyID != "" || c.Repository.SecretAccessKey != "" {
			return c, errors.New("choose one repository backend")
		}
		if c.Repository.SMB.Share == "" || c.Repository.SMB.Username == "" || c.Repository.SMB.Password == "" {
			return c, errors.New("SMB share, username and password are required")
		}
	}
	if c.Repository.Remote != nil {
		return c, errors.New("remote profiles are supported only on the replica")
	}
	if c.AutoRepair && c.Replica == nil {
		return c, errors.New("auto_repair requires a second copy")
	}
	if c.CheckRecoveryPhrase && c.SecretMode != "phrase" {
		return c, errors.New("check_recovery_phrase requires phrase mode")
	}
	if c.Replica != nil && c.Replica.Remote != nil {
		if err := store.ValidateRemote(*c.Replica); err != nil {
			return c, err
		}
	}
	if c.Repository.ObjectLockMode != "" || c.Repository.ObjectLockDays != 0 {
		return c, errors.New("Object Lock is supported only on the replica")
	}
	if c.Replica != nil && (c.Replica.ObjectLockMode != "" || c.Replica.ObjectLockDays != 0) {
		r := c.Replica
		if r.LocalPath != "" || r.SMB != nil || r.Bucket == "" || r.ObjectLockDays < 1 || r.ObjectLockDays > 36500 || (r.ObjectLockMode != "governance" && r.ObjectLockMode != "compliance") {
			return c, errors.New("S3 replica needs object_lock_mode governance or compliance and object_lock_days 1–36500")
		}
	}
	if c.Replica != nil {
		if (c.Replica.AccessKeyID == "") != (c.Replica.SecretAccessKey == "") ||
			(c.Replica.SessionToken != "" && c.Replica.AccessKeyID == "") {
			return c, errors.New("replica access_key_id and secret_access_key must be set together; session_token requires both")
		}
		if c.Replica.LocalPath == "" && c.Replica.Bucket == "" && c.Replica.SMB == nil && c.Replica.Remote == nil {
			return c, errors.New("replica requires a bucket, local_path or SMB share")
		}
		if c.Repository.LocalPath != "" && c.Replica.LocalPath != "" {
			primary := filepath.Clean(filepath.Join(c.Repository.LocalPath, c.Repository.Prefix))
			secondary := filepath.Clean(filepath.Join(c.Replica.LocalPath, c.Replica.Prefix))
			if primary == secondary || strings.HasPrefix(primary, secondary+string(filepath.Separator)) || strings.HasPrefix(secondary, primary+string(filepath.Separator)) {
				return c, errors.New("replica must use a separate repository path")
			}
		}
		if c.Repository.LocalPath == "" && c.Replica.LocalPath == "" &&
			c.Repository.SMB == nil && c.Replica.SMB == nil && c.Repository.Bucket == c.Replica.Bucket && c.Repository.Endpoint == c.Replica.Endpoint {
			return c, errors.New("replica must use a different bucket or S3 endpoint")
		}
		if c.Repository.SMB != nil && c.Replica.SMB != nil &&
			strings.EqualFold(c.Repository.SMB.Share, c.Replica.SMB.Share) && c.Repository.Prefix == c.Replica.Prefix {
			return c, errors.New("replica must use a separate SMB repository prefix or share")
		}
	}
	if c.Alerts != nil {
		if err := c.Alerts.validate(); err != nil {
			return c, err
		}
	}
	if c.Alerts != nil || c.Repository.AccessKeyID != "" || c.Repository.SMB != nil || (c.Replica != nil && (c.Replica.AccessKeyID != "" || c.Replica.SMB != nil)) {
		info, err := f.Stat()
		if err != nil {
			return c, err
		}
		if err := privatefile.CheckConfigOpen(f, info); err != nil {
			return c, err
		}
	}
	if c.VerifyDays == 0 {
		c.VerifyDays = 30
	}
	if c.BackupTime == "" {
		c.BackupTime = "02:15"
	}
	if len(c.BackupTime) != 5 {
		return c, errors.New("backup_time must be HH:MM in the server's local time zone")
	}
	if _, err := time.Parse("15:04", c.BackupTime); err != nil {
		return c, errors.New("backup_time must be HH:MM in the server's local time zone")
	}
	if _, err := parseRateHours(c.RateHours); err != nil {
		return c, err
	}
	if c.RateMiB < 0 || c.RateMiB > 10000 {
		return c, errors.New("transfer_mib_per_second must be between 0 and 10000")
	}
	if err := validateBackupInterval(c.BackupInterval); err != nil {
		return c, err
	}
	if c.ProtectionMaxAge != "" && c.ProtectionMaxAge != "auto" && c.ProtectionMaxAge != "off" {
		if _, err := parseScheduleInterval(c.ProtectionMaxAge); err != nil {
			return c, fmt.Errorf("protection_max_age: %w", err)
		}
	}
	for _, setting := range []struct{ name, value string }{
		{"verify_interval", c.VerifyInterval},
		{"prune_interval", c.PruneInterval},
	} {
		if _, err := parseScheduleInterval(setting.value); err != nil {
			return c, fmt.Errorf("%s: %w", setting.name, err)
		}
	}
	if c.Encryption == "" {
		c.Encryption = "on"
		c.encryptionDefaulted = true
	}
	if _, err := vault.NormalizeEncryption(c.Encryption); err != nil {
		return c, err
	}
	if c.RetentionDays == 0 {
		c.RetentionDays = 30
	}
	if c.RetentionDays < 1 || c.RetentionDays > 36500 {
		return c, errors.New("retention_days must be between 1 and 36500")
	}
	if c.Retention != nil {
		if err := c.Retention.Validate(); err != nil {
			return c, fmt.Errorf("retention: %w", err)
		}
	}
	for _, id := range c.PinnedSnapshots {
		if !validSnapshotID(id) {
			return c, errors.New("pinned_snapshots must contain full snapshot IDs")
		}
	}
	for name, days := range c.LegacyRetention {
		if !nameOK(name) || days < 1 || days > 36500 {
			return c, fmt.Errorf("invalid legacy retention for %q", name)
		}
	}
	if c.VerifyDays < 1 || c.VerifyDays > 3650 {
		return c, errors.New("verify_days must be between 1 and 3650")
	}
	if c.Compression == "" {
		c.Compression = "auto"
	}
	if err := validateCompression(c.Compression); err != nil {
		return c, err
	}
	if c.RestoreDrill == "" {
		c.RestoreDrill = "sample"
	}
	switch c.RestoreDrill {
	case "sample", "full", "sql":
	default:
		return c, errors.New("restore_drill must be sample, full or sql")
	}
	if c.SourceSnapshots == "" {
		c.SourceSnapshots = "off"
	}
	if c.SourceSnapshots != "auto" && c.SourceSnapshots != "required" && c.SourceSnapshots != "off" && c.SourceSnapshots != "vss" && c.SourceSnapshots != "vss-required" {
		return c, errors.New("source_snapshots must be off, vss, vss-required, auto or required")
	}
	if c.SecretMode == "" {
		c.SecretMode = "file"
	}
	if c.SecretMode != "file" && c.SecretMode != "phrase" {
		return c, errors.New("secret_mode must be file or phrase")
	}
	if !filepath.IsAbs(c.CacheDir) {
		return c, errors.New("cache_dir must be an absolute local path")
	}
	paths := []string{c.SecretFile, c.LocalVault, c.PublicKey, c.Repository.LocalPath}
	if c.Replica != nil {
		paths = append(paths, c.Replica.LocalPath)
	}
	for _, p := range paths {
		if p != "" && !filepath.IsAbs(p) {
			return c, fmt.Errorf("expected absolute path: %q", p)
		}
	}
	for _, p := range c.ProtectedPaths {
		if !filepath.IsAbs(p) {
			return c, fmt.Errorf("protected path must be absolute: %q", p)
		}
	}
	seen := make(map[string]bool)
	for i := range c.Jobs {
		j := &c.Jobs[i]
		if j.Path != "" {
			if len(j.Roots) != 0 || j.Database != nil {
				return c, errors.New("a file backup path cannot also have roots or a database")
			}
			if !filepath.IsAbs(j.Path) {
				return c, fmt.Errorf("backup path must be absolute: %q", j.Path)
			}
			j.Path = filepath.Clean(j.Path)
			if j.Name == "" {
				j.Name = generatedBackupName(j.Path)
			}
			if j.Alias == "" {
				j.Alias = defaultSourceName(j.Path)
			}
			if !nameOK(j.Alias) {
				return c, fmt.Errorf("%s: invalid alias %q", j.Path, j.Alias)
			}
			if j.KeepForever {
				if j.RetentionDays != 0 {
					return c, fmt.Errorf("%s: keep_forever conflicts with retention_days", j.Path)
				}
			} else if j.RetentionDays == 0 {
				j.RetentionDays = c.RetentionDays
			}
			j.Roots = []model.Root{{Name: j.Alias, Path: j.Path, Include: j.Include, Exclude: j.Exclude, Marker: j.Marker, Cautious: j.Cautious}}
		} else if j.Alias != "" || len(j.Include) != 0 || len(j.Exclude) != 0 || j.Marker != "" || j.Cautious || j.KeepForever {
			return c, fmt.Errorf("%s: file options require path", j.Name)
		}
		if !nameOK(j.Name) || seen[j.Name] {
			return c, fmt.Errorf("invalid or duplicate backup name %q", j.Name)
		}
		seen[j.Name] = true
		if j.Capture != nil {
			if len(j.Roots) > 0 || j.Database != nil {
				return c, errors.New("capture jobs must be separate from folders and databases")
			}
			if err := capture.Validate(*j.Capture); err != nil {
				return c, fmt.Errorf("%s: %w", j.Name, err)
			}
		} else if (len(j.Roots) == 0) == (j.Database == nil) {
			return c, fmt.Errorf("%s: specify either roots or database", j.Name)
		}
		if j.RetentionDays < 0 || j.RetentionDays > 36500 {
			return c, fmt.Errorf("%s: invalid retention_days", j.Name)
		}
		names := make(map[string]bool)
		for _, root := range j.Roots {
			if !nameOK(root.Name) || names[root.Name] || !filepath.IsAbs(root.Path) {
				return c, fmt.Errorf("%s: invalid or duplicate root %q", j.Name, root.Name)
			}
			names[root.Name] = true
			if root.Marker != "" && (!fs.ValidPath(root.Marker) || root.Marker == ".") {
				return c, fmt.Errorf("%s: invalid marker", root.Name)
			}
			for _, patterns := range [][]string{root.Include, root.Exclude} {
				for _, pattern := range patterns {
					if !fs.ValidPath(pattern) || pattern == "." || !ds.ValidatePattern(pattern) {
						return c, fmt.Errorf("%s: invalid relative pattern %q", root.Name, pattern)
					}
				}
			}
		}
		if db := j.Database; db != nil {
			if err := sqlbackup.ValidateScope(*db); err != nil {
				return c, fmt.Errorf("%s: %w", j.Name, err)
			}
			if db.Engine != "mysql" && db.Engine != "mariadb" && db.Engine != "postgresql" && db.Engine != "sqlite" {
				return c, fmt.Errorf("%s: unknown database engine", j.Name)
			}
			if db.Name == "" || strings.HasPrefix(db.Name, "-") || strings.ContainsAny(db.Name, "\x00\r\n") {
				return c, fmt.Errorf("%s: expected database name", j.Name)
			}
			if db.DefaultsFile != "" && !filepath.IsAbs(db.DefaultsFile) {
				return c, fmt.Errorf("%s: defaults_file must be an absolute path", j.Name)
			}
			if err := validateSQLConsistency(db.Consistency, db.LockTimeout); err != nil {
				return c, fmt.Errorf("%s: %w", j.Name, err)
			}
			if db.Consistency == model.SQLBestEffort && db.DefaultsFile != "" {
				return c, fmt.Errorf("%s: best-effort SQL backups require local socket authentication without a defaults_file", j.Name)
			}
		}
	}
	return c, nil
}

func (c Config) skipLockedFiles() bool { return c.SkipLockedFiles == nil || *c.SkipLockedFiles }

func (c Config) options(configPath string) model.Options {
	exclude := []string{configPath + ".labels", configPath + ".controls", configPath + ".last-start", configPath + ".timetable", configPath + ".connection-status", configPath + ".connection", configPath + ".console", configPath + ".console.lock", configPath, c.CacheDir, c.LocalVault, c.SecretFile, c.PublicKey, c.Repository.LocalPath}
	if systemRecord(configPath+".console") != configPath+".console" {
		exclude = append(exclude, consoleStateDir)
	}
	if c.Replica != nil {
		exclude = append(exclude, c.Replica.LocalPath)
		if c.Replica.Remote != nil {
			exclude = append(exclude, c.Replica.Remote.ConfigFile, c.Replica.Remote.ConfigFile+".old")
		}
	}
	if p := os.Getenv("AWS_SHARED_CREDENTIALS_FILE"); p != "" {
		exclude = append(exclude, p)
	} else if h, err := os.UserHomeDir(); err == nil {
		exclude = append(exclude, filepath.Join(h, ".aws", "credentials"))
	}
	exclude = append(exclude, c.ProtectedPaths...)
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		exclude = append(exclude, p)
	}
	for _, j := range c.Jobs {
		if j.Database != nil {
			exclude = append(exclude, j.Database.DefaultsFile)
		}
	}
	var paths []string
	for _, p := range exclude {
		if p != "" {
			abs, _ := filepath.Abs(p)
			paths = append(paths, abs)
		}
	}
	return model.Options{SQLExportLock: c.SQLExportLock, SQLCache: c.CacheDir, ExtendedMetadata: c.ExtendedMetadata, StreamManifest: true, Host: c.Host, CacheDir: c.CacheDir, Compression: c.Compression, SourceSnapshots: c.SourceSnapshots, StrictLockedFiles: !c.skipLockedFiles(), ExcludePaths: paths}
}
