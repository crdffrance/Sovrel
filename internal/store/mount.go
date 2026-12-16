package store

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// Use the same trusted helper as the cloud connector. No authentication
// material in command arguments, process output, or configuration files.
func MountCommand(ctx context.Context, addr, token, target string) (*exec.Cmd, error) {
	tool, err := remoteTool()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, tool, "mount", "sovrel:", target, "--read-only", "--vfs-cache-mode", "off", "--buffer-size", "1M", "--config", os.DevNull, "--log-level", "ERROR")
	cmd.Dir = filepath.Dir(tool)
	cmd.Env = []string{"LC_ALL=C", "RCLONE_CONFIG_SOVREL_TYPE=webdav", "RCLONE_CONFIG_SOVREL_URL=" + addr, "RCLONE_CONFIG_SOVREL_VENDOR=other", "RCLONE_CONFIG_SOVREL_BEARER_TOKEN=" + token}
	remoteProcess(cmd)
	if runtime.GOOS != "windows" {
		cmd.Env = append(cmd.Env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd, nil
}
