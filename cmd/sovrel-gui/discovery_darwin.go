//go:build darwin

package main

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

func discoverConnectedShares() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/sbin/mount").Output()
	if err != nil {
		return nil, err
	}
	var shares []string
	for _, line := range strings.Split(string(output), "\n") {
		if !strings.Contains(line, " (smbfs,") {
			continue
		}
		if before, _, found := strings.Cut(line, " on "); found {
			shares = append(shares, before)
		}
	}
	return uniqueShares(shares), nil
}
