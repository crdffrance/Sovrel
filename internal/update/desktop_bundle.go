package update

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func stageDesktopBundleInfo(ctx context.Context, target, tag string) (string, error) {
	version, _, err := parseInstalledVersion(tag)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(target)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular file: %s", target)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(target), ".sovrel-info-*.plist")
	if err != nil {
		return "", err
	}
	stage := file.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(stage)
		}
	}()
	if _, err := file.Write(current); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}

	bundleVersion := fmt.Sprintf("%d.%d.%d", version[0], version[1], version[2])
	for _, key := range []string{"CFBundleShortVersionString", "CFBundleVersion"} {
		command := exec.CommandContext(ctx, "/usr/bin/plutil", "-replace", key, "-string", bundleVersion, "--", stage)
		if output, err := command.CombinedOutput(); err != nil {
			return "", fmt.Errorf("set %s: %w: %s", key, err, strings.TrimSpace(string(output)))
		}
	}
	if err := os.Chmod(stage, info.Mode().Perm()); err != nil {
		return "", err
	}
	keep = true
	return stage, nil
}
