//go:build darwin

package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func checkSystemAgentPlanAccess(defaultConfig, planConfig string) error {
	if os.Geteuid() != 0 || filepath.Clean(defaultConfig) != macSystemConfig {
		return nil
	}
	if planConfig == "" {
		for _, path := range []string{macSystemAdmin, plansRoot(defaultConfig)} {
			if err := checkMacSystemPlanPath(path, true); err != nil {
				return err
			}
		}
		for _, path := range []string{"/Library", "/Library/Application Support", macProtectedRoot, macProtectedRoot + "/bin"} {
			if err := checkMacSystemPlanPath(path, true); err != nil {
				return err
			}
		}
		if err := checkMacSystemPlanPath(macProtectedCLI, false); err != nil {
			return err
		}
		return nil
	}
	if err := checkMacSystemPlanPath(planConfig, false); err != nil {
		return err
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
		if err := checkMacSystemPlanPath(item.path, item.directory); err != nil {
			return err
		}
	}
	return validateRootOperationState(c)
}

func validateRootOperationState(c Config) error {
	if os.Geteuid() != 0 {
		return nil
	}
	if err := checkMacSystemPlanPath(c.CacheDir, true); err != nil {
		return fmt.Errorf("root backup cache: %w", err)
	}
	for _, job := range c.Jobs {
		if job.Database != nil && job.Database.DefaultsFile != "" {
			if err := checkMacSystemPlanPath(job.Database.DefaultsFile, false); err != nil {
				return fmt.Errorf("root SQL credentials: %w", err)
			}
		}
	}
	return nil
}

func checkMacSystemPlanPath(path string, directory bool) error {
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
			return nil
		}
		if err != nil {
			return err
		}
		last := i == len(parts)-1
		if info.Mode()&os.ModeSymlink != 0 || (!last || directory) && !info.IsDir() || last && !directory && !info.Mode().IsRegular() {
			return fmt.Errorf("system agent refuses unsafe path %s", current)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		trustedStickyParent := current == "/private/tmp" && info.IsDir() && info.Mode()&os.ModeSticky != 0
		if !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 && !trustedStickyParent {
			return fmt.Errorf("system agent requires a root-owned path writable only by root: %s", current)
		}
		stickyParent = trustedStickyParent
		acl, err := macRootPathHasExtendedACL(current)
		if err != nil {
			return err
		}
		if acl {
			return fmt.Errorf("system agent refuses an extended ACL on %s", current)
		}
	}
	return nil
}
