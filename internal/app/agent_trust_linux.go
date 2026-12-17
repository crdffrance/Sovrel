//go:build linux

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// The installed system service runs as root. Its configuration and state
// must not be controlled by the account used by older Sovrel services.
func checkSystemAgentPlanAccess(defaultConfig, planConfig string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	binary := "/usr/local/bin/sovrel"
	switch filepath.Clean(defaultConfig) {
	case dsmConfig:
		binary = dsmCLI
	case "/etc/sovrel/config.yaml":
	default:
		return nil
	}
	if planConfig == "" {
		for _, item := range []struct {
			path      string
			directory bool
		}{
			{filepath.Dir(defaultConfig), true},
			{plansRoot(defaultConfig), true},
			{binary, false},
		} {
			if err := checkRootControlledPath(item.path, item.directory); err != nil {
				return err
			}
		}
		return nil
	}
	for _, item := range []struct {
		path      string
		directory bool
	}{
		{planConfig, false},
		{plansRoot(defaultConfig), true},
	} {
		if err := checkRootControlledPath(item.path, item.directory); err != nil {
			return err
		}
	}
	c, err := readConfig(planConfig)
	if err != nil {
		return err
	}
	for _, item := range []struct {
		path      string
		directory bool
	}{
		{c.CacheDir, true},
		{c.LocalVault, false},
		{c.SecretFile, false},
		{c.PublicKey, false},
	} {
		if item.path == "" {
			continue
		}
		if err := checkRootControlledPath(item.path, item.directory); err != nil {
			return err
		}
	}
	return validateRootOperationState(c)
}

// Check every component rather than only the leaf: a root-owned file inside
// a directory writable by the legacy service account is still replaceable.
func checkRootControlledPath(path string, directory bool) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("system agent path must be absolute: %s", path)
	}
	clean := filepath.Clean(path)
	current := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(clean, current), current)
	stickyParent := false
	for i, part := range parts {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if stickyParent {
				return fmt.Errorf("system agent refuses a missing path under a writable temporary directory: %s", current)
			}
			return nil // An existing trusted ancestor owns future creation.
		}
		if err != nil {
			return err
		}
		last := i == len(parts)-1
		if info.Mode()&os.ModeSymlink != 0 || (!last || directory) && !info.IsDir() || last && !directory && !info.Mode().IsRegular() {
			return fmt.Errorf("system agent refuses unsafe path %s", current)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != 0 {
			return fmt.Errorf("system agent requires root ownership of %s", current)
		}
		trustedStickyParent := (current == "/tmp" || current == "/var/tmp") && info.IsDir() && info.Mode()&os.ModeSticky != 0
		if info.Mode().Perm()&0022 != 0 && !trustedStickyParent {
			return fmt.Errorf("system agent refuses writable path %s", current)
		}
		stickyParent = trustedStickyParent
	}
	return nil
}

func validateRootOperationState(c Config) error {
	if os.Geteuid() != 0 {
		return nil
	}
	if err := checkRootControlledPath(c.CacheDir, true); err != nil {
		return fmt.Errorf("root backup cache: %w", err)
	}
	for _, job := range c.Jobs {
		if job.Database != nil && job.Database.DefaultsFile != "" {
			if err := checkRootControlledPath(job.Database.DefaultsFile, false); err != nil {
				return fmt.Errorf("root SQL credentials: %w", err)
			}
		}
	}
	return nil
}
