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
			// The mount table can include account information and escapes in
			// the remote path. Pass on only the host and directory as a URL.
			server, path, ok := strings.Cut(strings.TrimPrefix(before, "//"), "/")
			if ok {
				server = server[strings.LastIndexByte(server, '@')+1:]
				shares = append(shares, "smb://"+server+"/"+path)
			}
		}
	}
	return uniqueShares(shares), nil
}
