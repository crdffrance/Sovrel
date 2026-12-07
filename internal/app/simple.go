package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// extractBackupPaths keeps the familiar job/flag syntax while accepting
// repeatable --path options in any position.
func extractBackupPaths(args []string) ([]string, []string, error) {
	var paths, remaining []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--path":
			if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return nil, nil, errors.New("--path requires an absolute directory")
			}
			i++
			paths = append(paths, args[i])
		case strings.HasPrefix(arg, "--path="):
			value := strings.TrimPrefix(arg, "--path=")
			if value == "" {
				return nil, nil, errors.New("--path requires an absolute directory")
			}
			paths = append(paths, value)
		default:
			remaining = append(remaining, arg)
		}
	}
	return paths, remaining, nil
}

func fileJob(c Config, name string) model.Job {
	for _, job := range c.Jobs {
		if job.Name == name && job.Database == nil {
			return job
		}
	}
	return model.Job{}
}

func prepareBackupPaths(ctx context.Context, configPath string, c Config, paths []string, requested string, dry bool, workers int, out, log io.Writer) (string, Config, error) {
	selected := requested
	if selected != "" && !nameOK(selected) {
		return "", c, errors.New("invalid backup job name")
	}
	for i, source := range paths {
		if !filepath.IsAbs(source) {
			return "", c, fmt.Errorf("%q must be an absolute directory path", source)
		}
		source = filepath.Clean(source)
		paths[i] = source
		info, err := os.Stat(source)
		if err != nil {
			return "", c, err
		}
		if !info.IsDir() {
			return "", c, fmt.Errorf("%s is not a directory", source)
		}
		for _, forbidden := range []string{c.Repository.LocalPath, c.CacheDir, c.LocalVault, c.SecretFile, c.PublicKey} {
			if forbidden != "" && (source == forbidden || sourceContains(forbidden, source)) {
				return "", c, fmt.Errorf("cannot back up %s: it is inside Sovrel's local state", source)
			}
		}
		for _, protected := range c.ProtectedPaths {
			if source == protected || sourceContains(protected, source) {
				return "", c, fmt.Errorf("cannot back up %s: it is a protected path", source)
			}
		}
		for _, job := range c.Jobs {
			for _, root := range job.Roots {
				if filepath.Clean(root.Path) != source {
					continue
				}
				if selected != "" && selected != job.Name {
					return "", c, fmt.Errorf("%s is already in backup %s; use that job", source, job.Name)
				}
				selected = job.Name
			}
		}
	}
	if selected == "" {
		for _, job := range c.Jobs {
			if job.Database != nil {
				continue
			}
			if selected != "" {
				return "", c, errors.New("several file backups exist; choose one with backup JOB --path DIR")
			}
			selected = job.Name
		}
		if selected == "" {
			selected = "files"
		}
	}
	for _, job := range c.Jobs {
		if job.Name == selected && job.Database != nil {
			return "", c, fmt.Errorf("%s is a database backup; choose a file backup", selected)
		}
	}
	if dry {
		job := model.Job{Name: selected}
		used := make(map[string]bool)
		for _, source := range paths {
			root := model.Root{Name: defaultSourceName(source), Path: source}
			for _, configured := range fileJob(c, selected).Roots {
				if filepath.Clean(configured.Path) == source {
					root = configured
					break
				}
			}
			base := root.Name
			for suffix := 2; used[root.Name]; suffix++ {
				root.Name = fmt.Sprintf("%s-%d", base, suffix)
			}
			used[root.Name] = true
			job.Roots = append(job.Roots, root)
		}
		opt := c.options(configPath)
		opt.Workers = workers
		return selected, c, engine.Preview(ctx, opt, job, out)
	}
	for _, source := range paths {
		if err := addSource(configPath, []string{"--job", selected, source}, out, log); err != nil {
			return "", c, err
		}
	}
	updated, err := readConfig(configPath)
	return selected, updated, err
}

// Absolute paths are translated through the configured source aliases. The
// existing archive-relative --path syntax remains valid for offline recovery.
func resolveRestorePath(c Config, selection, jobName string) (string, string, error) {
	if selection == "" || !filepath.IsAbs(selection) {
		return selection, jobName, nil
	}
	selection = filepath.Clean(selection)
	type match struct{ archive, job, source string }
	var matches []match
	for _, job := range c.Jobs {
		if jobName != "" && job.Name != jobName {
			continue
		}
		for _, root := range job.Roots {
			source := filepath.Clean(root.Path)
			if selection != source && !sourceContains(source, selection) {
				continue
			}
			rel, err := filepath.Rel(source, selection)
			if err != nil {
				return "", "", err
			}
			archive := root.Name
			if rel != "." {
				archive += "/" + filepath.ToSlash(rel)
			}
			matches = append(matches, match{archive, job.Name, source})
		}
	}
	if len(matches) == 0 {
		return "", "", fmt.Errorf("%s is not inside a configured backup source; use backup list or an archive-relative --path", selection)
	}
	sort.Slice(matches, func(i, j int) bool { return len(matches[i].source) > len(matches[j].source) })
	if len(matches) > 1 && len(matches[0].source) == len(matches[1].source) && matches[0].job != matches[1].job {
		return "", "", fmt.Errorf("%s belongs to several backups; specify --job NAME", selection)
	}
	return matches[0].archive, matches[0].job, nil
}

func findLatestSnapshot(ctx context.Context, s store.Store, v *vault.Vault, host string, allHosts bool, job, selection string, workers int) (model.Snapshot, error) {
	snaps, err := engine.ListSnapshots(ctx, s, v, workers)
	if err != nil {
		return model.Snapshot{}, err
	}
	for i := len(snaps) - 1; i >= 0; i-- {
		snap := snaps[i]
		if (!allHosts && snap.Host != host) || (job != "" && snap.Job != job) {
			continue
		}
		if selection == "" {
			return snap, nil
		}
		full, err := engine.ReadSnapshot(ctx, s, v, snap.ID)
		if err != nil {
			return model.Snapshot{}, err
		}
		for _, entry := range full.Entries {
			if entry.Path == selection {
				return snap, nil
			}
		}
	}
	return model.Snapshot{}, errors.New("no matching snapshot found; run restore list to see available backups")
}
