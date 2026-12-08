//go:build darwin || windows

package main

import (
	"errors"
	"net/url"
	"sort"
	"strings"
)

func normalizeSMBShare(raw string) (string, error) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	raw = strings.TrimPrefix(raw, "//")
	parts := strings.Split(raw, "/")
	if len(parts) < 2 {
		return "", errors.New("missing share")
	}
	server := parts[0]
	if at := strings.LastIndexByte(server, '@'); at >= 0 {
		server = server[at+1:]
	}
	share, err := url.PathUnescape(parts[1])
	if err != nil || server == "" || share == "" || strings.ContainsAny(server+share, "\x00\r\n\\:@?#") || strings.Contains(share, "/") {
		return "", errors.New("invalid SMB share")
	}
	return "//" + server + "/" + share, nil
}

func uniqueShares(values []string) []string {
	seen := make(map[string]bool, len(values))
	var result []string
	for _, value := range values {
		if share, err := normalizeSMBShare(value); err == nil && !seen[strings.ToLower(share)] {
			seen[strings.ToLower(share)] = true
			result = append(result, share)
		}
	}
	sort.Strings(result)
	return result
}

func (s *Service) DiscoverShares() ([]string, error) { return discoverConnectedShares() }
