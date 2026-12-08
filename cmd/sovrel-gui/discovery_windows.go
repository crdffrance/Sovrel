//go:build windows

package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

func discoverConnectedShares() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Get-SmbMapping | Where-Object Status -eq 'OK' | Select-Object -ExpandProperty RemotePath | ConvertTo-Json -Compress").Output()
	if err != nil {
		return nil, err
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
