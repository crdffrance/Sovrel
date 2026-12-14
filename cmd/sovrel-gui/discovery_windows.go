//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func discoverConnectedShares() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := `[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Get-SmbMapping -ErrorAction Stop | Where-Object Status -eq 'OK' | Select-Object -ExpandProperty RemotePath | ConvertTo-Json -Compress`
	systemDir, err := windows.KnownFolderPath(windows.FOLDERID_System, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, filepath.Join(systemDir, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", script)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	output, err := command.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("Windows did not finish listing connected SMB shares: %w", ctx.Err())
		}
		return nil, fmt.Errorf("list connected SMB shares: %w", err)
	}
	value := strings.TrimSpace(string(output))
	if value == "" || value == "null" {
		return nil, nil
	}
	var many []string
	if strings.HasPrefix(value, "[") {
		if err := json.Unmarshal([]byte(value), &many); err != nil {
			return nil, err
		}
	} else {
		var single string
		if err := json.Unmarshal([]byte(value), &single); err != nil {
			return nil, err
		}
		many = []string{single}
	}
	return uniqueShares(many), nil
}
