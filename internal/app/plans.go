package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

// Plan is an independent configuration, repository identity and schedule.
// The original config.yaml remains the default plan so existing backups stay readable.
type Plan struct {
	Name   string
	Config string
}

type PlanInfo struct {
	Name             string
	DisplayName      string
	Destination      string
	DestinationLabel string
	Encryption       string
	Compression      string
	RetentionDays    int
	Retention        *maint.RetentionTiers
	Sources          int
	Schedule         string
	LastSuccess      time.Time
	NextBackup       time.Time
	LastError        string
	Running          bool
	NeedsSetup       bool
}

// ListPlanInfo reads local plan metadata only. It never contacts a repository.
func ListPlanInfo(defaultConfig string) ([]PlanInfo, error) {
	plans, err := ListPlans(defaultConfig)
	if err != nil {
		return nil, err
	}
	infos := make([]PlanInfo, 0, len(plans))
	for _, plan := range plans {
		info := PlanInfo{Name: plan.Name}
		config, err := readConfig(plan.Config)
		if err != nil {
			info.NeedsSetup = true
			infos = append(infos, info)
			continue
		}
		info.Destination = planDestination(config)
		info.DestinationLabel = planDestinationLabel(config)
		info.DisplayName = desktopPlanLabel(config.LocalVault)
		info.Encryption = desktopPlanEncryption(config.LocalVault)
		info.Compression = config.Compression
		info.RetentionDays, info.Retention = config.RetentionDays, config.Retention
		info.NeedsSetup = config.LocalVault != "" && checkRegular(desktopSetupMarker(config.LocalVault)) == nil
		for _, job := range config.Jobs {
			if job.Database != nil || job.Capture != nil {
				info.Sources++
			} else {
				info.Sources += len(job.Roots)
			}
		}
		config = effectiveSchedule(plan.Config, config)
		info.Schedule = backupScheduleLabel(config)
		info.Running, _ = daemonRunning(config.CacheDir)
		state, err := readDaemonState(config.CacheDir)
		if err == nil {
			state = state.withManualBackup(config.CacheDir)
			info.LastSuccess = state.LastSuccess
			if info.Running {
				info.NextBackup, _ = scheduledBackupStatus(time.Now(), state, config)
			}
			for _, problem := range []string{pendingAlert(config), state.LastError, state.Verify.LastError, state.Prune.LastError} {
				if problem != "" {
					info.LastError = problem
					break
				}
			}
		}
		infos = append(infos, info)
	}
	return infos, nil
}

func defaultPlanName(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

// PlanDestination returns a display name without exposing repository credentials.
func PlanDestination(configPath string) (string, error) {
	c, err := readConfig(configPath)
	if err != nil {
		return "", err
	}
	return planDestination(c), nil
}

func planDestination(c Config) string {
	if c.Repository.SMB != nil {
		return c.Repository.SMB.Address() + "/" + c.Repository.Prefix
	}
	if c.Repository.Bucket != "" {
		return "s3://" + c.Repository.Bucket + "/" + c.Repository.Prefix
	}
	return filepath.Join(c.Repository.LocalPath, c.Repository.Prefix)
}

func planDestinationLabel(c Config) string {
	switch {
	case c.Repository.Remote != nil:
		return c.Repository.Remote.Provider + " · " + c.Repository.Prefix
	case c.Repository.SMB != nil:
		return c.Repository.SMB.Address()
	case c.Repository.Bucket != "":
		return "S3 · " + c.Repository.Bucket
	case c.Repository.LocalPath != "":
		folder := filepath.Clean(c.Repository.LocalPath)
		if filepath.Dir(folder) != folder {
			folder = filepath.Base(folder)
		}
		return "Local · " + folder
	default:
		return ""
	}
}

func validPlanName(name string) bool {
	if len(name) < 1 || len(name) > 64 || name == "default" {
		return false
	}
	for i, r := range name {
		if r > 127 || !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || i > 0 && (r == '-' || r == '_')) {
			return false
		}
	}
	return true
}

func plansRoot(defaultConfig string) string {
	return filepath.Join(filepath.Dir(defaultConfig), "plans")
}

// PlanRemoved reports whether a configuration was moved out of the active plans.
func PlanRemoved(config string) bool {
	if config == "" {
		return false
	}
	_, err := os.Lstat(config)
	return errors.Is(err, os.ErrNotExist) && checkRegular(config+".removed") == nil
}

// RemovePlan retires scheduling by moving only the configuration. Paths in the
// saved configuration, including local repositories and recovery files, stay valid.
func RemovePlan(defaultConfig, name string) (string, error) {
	config, err := PlanConfigPath(defaultConfig, name)
	if err != nil {
		return "", err
	}
	if err := checkRegular(config); err != nil {
		return "", fmt.Errorf("backup plan %q could not be removed: %w", name, err)
	}
	saved := config + ".removed"
	if _, err := os.Lstat(saved); err == nil {
		return "", fmt.Errorf("saved configuration already exists at %s", saved)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(config, saved); err != nil {
		return "", fmt.Errorf("save the removed plan configuration: %w", err)
	}
	return saved, nil
}

// PlanConfigPath resolves a named plan next to the legacy default configuration.
func PlanConfigPath(defaultConfig, name string) (string, error) {
	if name == "default" {
		return defaultConfig, nil
	}
	if !validPlanName(name) {
		return "", fmt.Errorf("invalid plan name %q: use letters, numbers, - or _ (up to 64 characters)", name)
	}
	root := plansRoot(defaultConfig)
	dir := filepath.Join(root, name)
	config := filepath.Join(dir, "config.yaml")
	for _, candidate := range []string{root, dir, config} {
		info, err := os.Lstat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing symbolic link in plan path %s", candidate)
		}
		if candidate == config && !info.Mode().IsRegular() || candidate != config && !info.IsDir() {
			return "", fmt.Errorf("invalid plan path %s", candidate)
		}
	}
	return config, nil
}

// ListPlans does not parse credentials and never follows plan directory symlinks.
func ListPlans(defaultConfig string) ([]Plan, error) {
	plans := []Plan{}
	if info, err := os.Lstat(defaultConfig); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("default plan configuration is not a regular file")
		}
		plans = append(plans, Plan{Name: "default", Config: defaultConfig})
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	root := plansRoot(defaultConfig)
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return plans, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("plans directory is not a directory")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !validPlanName(entry.Name()) || !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		config := filepath.Join(root, entry.Name(), "config.yaml")
		if info, err := os.Lstat(config); err == nil && info.Mode().IsRegular() {
			plans = append(plans, Plan{Name: entry.Name(), Config: config})
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return plans, nil
}

func planLayout(base setupLayout, name string) (setupLayout, error) {
	config, err := PlanConfigPath(base.config, name)
	if err != nil {
		return setupLayout{}, err
	}
	if name == "default" {
		return base, nil
	}
	dir := filepath.Dir(config)
	kit := filepath.Join(base.kit, name)
	state := dir
	if base.user != "" {
		state = filepath.Join(filepath.Dir(base.vault), "plans", name)
	}
	return setupLayout{
		plan: true, planName: name, admin: dir, config: config, vault: filepath.Join(state, "vault.json"),
		protected: []string{base.admin, base.kit, filepath.Dir(base.vault)},
		secret:    filepath.Join(dir, "secret"), public: filepath.Join(dir, "recovery-public.json"),
		cache: filepath.Join(state, "cache"), kit: kit,
		localRepo: filepath.Join(state, "repository"), user: base.user, bin: base.bin,
	}, nil
}

func preparePlanIdentity(layout setupLayout) error {
	uid, gid, err := setupIdentity(layout)
	if err != nil {
		return err
	}
	state := filepath.Dir(layout.vault)
	for _, directory := range []string{filepath.Dir(layout.admin), layout.admin, filepath.Dir(state), state, layout.kit} {
		if info, err := os.Lstat(directory); err == nil && !info.IsDir() {
			return fmt.Errorf("refusing non-directory plan path %s", directory)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		configDir := layout.user != "" && (directory == filepath.Dir(layout.admin) || directory == layout.admin)
		mode := os.FileMode(0700)
		if configDir {
			mode = 0750
		}
		if err := os.MkdirAll(directory, mode); err != nil {
			return err
		}
		if err := privatefile.Restrict(directory, mode); err != nil {
			return err
		}
		ownerUID, ownerGID := uid, gid
		if directory == layout.kit {
			ownerUID, ownerGID = os.Geteuid(), os.Getegid()
		} else if configDir {
			ownerUID = 0
		}
		if runtime.GOOS != "windows" && (ownerUID != os.Geteuid() || ownerGID != os.Getegid()) {
			if err := os.Chown(directory, ownerUID, ownerGID); err != nil {
				return err
			}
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
			return errors.New("plan public key differs from the recovery kit")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeSetupFile(layout.public, data, 0600, uid, gid)
}
