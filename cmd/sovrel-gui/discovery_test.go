//go:build darwin || windows

package main

import "testing"

func TestNormalizeSMBShare(t *testing.T) {
	got := uniqueShares([]string{`//user@server.local/Backups`, `\\SERVER.LOCAL\Backups`, `//server.local/bad%2Fname`, `//server.local/Other%20Files`})
	if len(got) != 2 || got[0] != "//server.local/Backups" || got[1] != "//server.local/Other Files" {
		t.Fatalf("discovered shares: %#v", got)
	}
}
