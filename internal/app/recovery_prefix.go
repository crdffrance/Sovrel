package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	ErrTooManyRecoveryFolders = errors.New("too many local backup folders. Choose a specific repository folder")
	generatedRecoveryName     = regexp.MustCompile("^[0-9]{8}-[0-9]{6}-[0-9a-f]{12}$")
)

// RecoveryPrefixes prefers the exact location. Only when a local folder has
// no direct header or explicit prefix do we inspect Sovrel's own layout.
// Discovery never reads manifests or extracts a secret from the destination.
func RecoveryPrefixes(ctx context.Context, req DesktopSetup) ([]string, error) {
	err := TestDesktopRecoverySource(ctx, req)
	if err == nil {
		return []string{req.Prefix}, nil
	}
	if req.RepositoryType != "local" || req.Prefix != "" || !errors.Is(err, ErrDesktopRecoveryNotFound) {
		return nil, err
	}
	root, openErr := os.OpenRoot(req.LocalPath)
	if openErr != nil {
		return nil, openErr
	}
	defer root.Close()
	const base = "sovrel"
	info, statErr := root.Lstat(base)
	if errors.Is(statErr, os.ErrNotExist) || statErr == nil && !info.IsDir() {
		return nil, err
	}
	if statErr != nil {
		return nil, statErr
	}
	budget := 512
	dirs := func(parent string) ([]string, error) {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		f, e := root.Open(parent)
		if e != nil {
			return nil, e
		}
		defer f.Close()
		entries, e := f.ReadDir(budget + 1)
		if e != nil && !errors.Is(e, io.EOF) {
			return nil, e
		}
		budget -= len(entries)
		if budget < 0 {
			return nil, ErrTooManyRecoveryFolders
		}
		var result []string
		for _, ent := range entries {
			name := ent.Name()
			if !ent.IsDir() || strings.Contains(name, "\\") || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) != -1 {
				continue
			}
			result = append(result, filepath.Join(parent, name))
		}
		return result, nil
	}
	hosts, e := dirs(base)
	if e != nil {
		return nil, e
	}
	var found []string
	candidate := func(rel string) bool {
		// Reject links and special files before offering a location. The chosen
		// header is checked by the normal store and vault readers before unlock.
		dir, e := root.Lstat(filepath.Join(rel, "repo"))
		if e != nil || !dir.IsDir() {
			return false
		}
		header, e := root.Lstat(filepath.Join(rel, "repo", "recovery-v1"))
		if e != nil || !header.Mode().IsRegular() {
			return false
		}
		found = append(found, filepath.ToSlash(rel))
		return true
	}
	for _, host := range hosts {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if candidate(host) {
			continue
		}
		children, e := dirs(host)
		if e != nil {
			return nil, e
		}
		for _, child := range children {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if generatedRecoveryName.MatchString(filepath.Base(child)) {
				candidate(child)
			}
		}
	}
	if len(found) == 0 {
		return nil, err
	}
	slices.Sort(found)
	if len(found) == 1 {
		req.Prefix = found[0]
		if e := TestDesktopRecoverySource(ctx, req); e != nil {
			return nil, e
		}
	}
	return found, nil
}
