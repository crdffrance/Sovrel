package main

import "testing"

func TestNormalizeSMBShare(t *testing.T) {
	got := uniqueShares([]string{`//server.local/Backups`, `\\SERVER.LOCAL\Backups`, `smb://server.local/bad%2Fname`, `smb://server.local/Other%20Files/Team%20Files`})
	if len(got) != 2 || got[0] != "//server.local/Backups" || got[1] != "//server.local/Other Files/Team Files" {
		t.Fatalf("discovered shares: %#v", got)
	}
}
