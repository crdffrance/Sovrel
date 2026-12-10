package main

import (
	"sort"
	"strings"

	"sovrel.local/sovrel/internal/store"
)

func uniqueShares(values []string) []string {
	seen := make(map[string]bool, len(values))
	var result []string
	for _, value := range values {
		share, folder, err := store.ParseSMBPath(value)
		if err != nil {
			continue
		}
		if folder != "" {
			share += "/" + folder
		}
		key := strings.ToLower(share)
		if !seen[key] {
			seen[key] = true
			result = append(result, share)
		}
	}
	sort.Strings(result)
	return result
}

func (s *Service) DiscoverShares() ([]string, error) { return discoverConnectedShares() }
