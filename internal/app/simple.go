package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	ds "github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func filterPatterns(source, raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var result []string
	for _, value := range strings.Split(raw, ",") {
		pattern := strings.TrimSpace(value)
		if filepath.IsAbs(pattern) {
			if !sourceContains(source, pattern) {
				return nil, fmt.Errorf("filter %q is outside %s", pattern, source)
			}
			rel, err := filepath.Rel(source, pattern)
			if err != nil {
				return nil, err
			}
			pattern = filepath.ToSlash(rel)
		}
		pattern = strings.TrimSuffix(pattern, "/")
		if !fs.ValidPath(pattern) || pattern == "." || !ds.ValidatePattern(pattern) {
			return nil, fmt.Errorf("invalid filter pattern %q", pattern)
		}
		if !slices.Contains(result, pattern) {
			result = append(result, pattern)
		}
	}
	return result, nil
}

func saveFileFilters(configPath, source string, include, exclude []string) error {
	if len(include) == 0 && len(exclude) == 0 {
		return nil
	}
	return editConfigYAML(configPath, func(config *yaml.Node) error {
		jobs := yamlField(config, "backups")
		if jobs == nil || jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		for _, job := range jobs.Content {
			field := yamlField(job, "path")
			if field == nil || filepath.Clean(field.Value) != source {
				continue
			}
			for _, key := range []string{"include", "exclude"} {
				patterns := include
				if key == "exclude" {
					patterns = exclude
				}
				if len(patterns) == 0 {
					continue
				}
				list := yamlField(job, key)
				if list == nil {
					list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
					job.Content = append(job.Content, yamlScalar(key), list)
				}
				if list.Kind != yaml.SequenceNode {
					return fmt.Errorf("%s must be a YAML list", key)
				}
				for _, pattern := range patterns {
					found := false
					for _, existing := range list.Content {
						found = found || existing.Value == pattern
					}
					if !found {
						list.Content = append(list.Content, yamlScalar(pattern))
					}
				}
			}
			return nil
		}
		return fmt.Errorf("source %s disappeared while editing", source)
	})
}

func nameMigratedSource(configPath, source, name string) error {
	return editConfigYAML(configPath, func(config *yaml.Node) error {
		jobs := yamlField(config, "backups")
		if jobs == nil || jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		for _, job := range jobs.Content {
			field := yamlField(job, "path")
			if field == nil || filepath.Clean(field.Value) != source {
				continue
			}
			if current := yamlField(job, "name"); current != nil {
				current.Value = name
			} else {
				job.Content = append(job.Content, yamlScalar("name"), yamlScalar(name))
			}
			return nil
		}
		return fmt.Errorf("source %s disappeared while naming", source)
	})
}

func isFilesCommand(value string) bool {
	return value == "files" || value == "fs" || value == "filesystem"
}

func runListFiles(configPath string, out io.Writer) error {
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "BACKUP NAME\tPATH")
	for _, job := range restoreCatalog(configPath, c) {
		for _, root := range job.Roots {
			fmt.Fprintf(out, "%s\t%s\n", job.Name, root.Path)
		}
	}
	return nil
}

func runDeleteFiles(configPath string, args []string, out, log io.Writer) error {
	f := flag.NewFlagSet("delete files", flag.ContinueOnError)
	f.SetOutput(log)
	var source, name string
	f.StringVar(&source, "path", "", "configured source path")
	f.StringVar(&source, "p", "", "configured source path")
	f.StringVar(&name, "name", "", "backup name")
	f.StringVar(&name, "n", "", "backup name")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (source == "") == (name == "") {
		return errors.New("delete files requires --path DIR or --name NAME")
	}
	if name != "" {
		c, err := readConfig(configPath)
		if err != nil {
			return err
		}
		for _, job := range c.Jobs {
			if job.Name == name && job.Database == nil && job.Capture == nil {
				if len(job.Roots) != 1 {
					return errors.New("grouped backup has several paths; run config simplify or delete by --path")
				}
				source = job.Roots[0].Path
				break
			}
		}
		if source == "" {
			return fmt.Errorf("no file backup named %s", name)
		}
	}
	return removeSource(configPath, []string{source}, out, log)
}

// An empty shell expansion must never widen a selection to a full restore.
func restorePattern(target *string) func(string) error {
	return func(value string) error {
		if value == "" || *target != "" {
			return errors.New("provide a single nonempty pattern per restore flag")
		}
		*target = value
		return nil
	}
}

func rewriteRestoreFilesArgs(args []string, log io.Writer) ([]string, error) {
	f := flag.NewFlagSet("restore files", flag.ContinueOnError)
	f.SetOutput(log)
	var name, destination, snapshot, include, includeGlob, excludeGlob string
	var preview bool
	f.Func("include-glob", "match archive paths", restorePattern(&includeGlob))
	f.Func("exclude-glob", "exclude archive paths", restorePattern(&excludeGlob))
	f.BoolVar(&preview, "preview", false, "check the selection without writing files")
	var latest bool
	workers := 0
	f.StringVar(&name, "name", "", "backup name")
	f.StringVar(&name, "n", "", "backup name")
	f.StringVar(&destination, "path", "", "restore destination")
	f.StringVar(&destination, "p", "", "restore destination")
	f.StringVar(&snapshot, "snapshot", "", "snapshot ID")
	f.StringVar(&snapshot, "s", "", "snapshot ID")
	f.StringVar(&include, "include", "", "one archive-relative path to restore")
	f.BoolVar(&latest, "latest", false, "use the latest snapshot")
	f.IntVar(&workers, "workers", 0, "concurrent repository operations")
	f.IntVar(&workers, "concurrent", 0, "concurrent repository operations")
	if err := f.Parse(args); err != nil {
		return nil, err
	}
	if f.NArg() != 0 || destination == "" || (latest && snapshot != "") {
		return nil, errors.New("restore files requires --path DEST and either --latest or --snapshot ID")
	}
	include = strings.TrimSuffix(include, "/")
	if include != "" && !fs.ValidPath(include) {
		return nil, errors.New("restore files --include accepts one relative file or directory path")
	}
	if snapshot == "" {
		snapshot = "latest"
	}
	result := []string{snapshot, "--to", destination}
	if includeGlob != "" {
		result = append(result, "--include-glob", includeGlob)
	}
	if excludeGlob != "" {
		result = append(result, "--exclude-glob", excludeGlob)
	}
	if preview {
		result = append(result, "--preview")
	}
	if name != "" {
		result = append(result, "--job", name)
	}
	if include != "" {
		result = append(result, "--path", include)
	}
	if workers != 0 {
		result = append(result, "--workers", fmt.Sprint(workers))
	}
	return result, nil
}

// extractBackupPaths keeps the familiar job/flag syntax while accepting
// repeatable --path options in any position.
func extractBackupPaths(args []string) ([]string, []string, error) {
	var paths, remaining []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--path" || arg == "-p":
			if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return nil, nil, errors.New("--path requires an absolute directory")
			}
			i++
			paths = append(paths, args[i])
		case strings.HasPrefix(arg, "--path=") || strings.HasPrefix(arg, "-p="):
			value := strings.TrimPrefix(strings.TrimPrefix(arg, "--path="), "-p=")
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
		if job.Name == name && job.Database == nil && job.Capture == nil {
			return job
		}
	}
	return model.Job{}
}

func prepareBackupPaths(ctx context.Context, configPath string, c Config, paths []string, requested string, dry bool, workers int, includeRaw, excludeRaw string, out, log io.Writer) ([]string, Config, error) {
	if requested != "" && !nameOK(requested) {
		return nil, c, errors.New("invalid backup name")
	}
	if requested != "" && len(paths) != 1 {
		return nil, c, errors.New("--name can only be used with one --path")
	}
	type filters struct{ include, exclude []string }
	parsed := make(map[string]filters)
	for i, source := range paths {
		if !filepath.IsAbs(source) {
			return nil, c, fmt.Errorf("%q must be an absolute directory path", source)
		}
		source = filepath.Clean(source)
		paths[i] = source
		info, err := os.Stat(source)
		if err != nil {
			return nil, c, err
		}
		if !info.IsDir() {
			return nil, c, fmt.Errorf("%s is not a directory", source)
		}
		for _, forbidden := range []string{c.Repository.LocalPath, c.CacheDir, c.LocalVault, c.SecretFile, c.PublicKey} {
			if forbidden != "" && (source == forbidden || sourceContains(forbidden, source)) {
				return nil, c, fmt.Errorf("cannot back up %s: it is inside Sovrel's local state", source)
			}
		}
		for _, protected := range c.ProtectedPaths {
			if source == protected || sourceContains(protected, source) {
				return nil, c, fmt.Errorf("cannot back up %s: it is a protected path", source)
			}
		}
		include, err := filterPatterns(source, includeRaw)
		if err != nil {
			return nil, c, err
		}
		exclude, err := filterPatterns(source, excludeRaw)
		if err != nil {
			return nil, c, err
		}
		parsed[source] = filters{include, exclude}
	}
	if dry {
		var selected []string
		for _, source := range paths {
			include, exclude := parsed[source].include, parsed[source].exclude
			job := model.Job{Name: generatedBackupName(source), Roots: []model.Root{{Name: defaultSourceName(source), Path: source}}}
			for _, configured := range c.Jobs {
				for _, root := range configured.Roots {
					if filepath.Clean(root.Path) == source {
						job.Name, job.Roots = configured.Name, []model.Root{root}
					}
				}
			}
			if requested != "" {
				if job.Name != generatedBackupName(source) && job.Name != requested {
					return nil, c, fmt.Errorf("%s is already named %s", source, job.Name)
				}
				job.Name = requested
			}
			job.Roots[0].Include = append(job.Roots[0].Include, include...)
			job.Roots[0].Exclude = append(job.Roots[0].Exclude, exclude...)
			opt := c.options(configPath)
			opt.Workers = workers
			if err := engine.Preview(ctx, opt, job, out); err != nil {
				return nil, c, err
			}
			selected = append(selected, job.Name)
		}
		return selected, c, nil
	}
	legacy := false
	for _, job := range c.Jobs {
		// Do not split unrelated legacy groups just to append a new folder.
		if job.Path == "" {
			for _, root := range job.Roots {
				if _, ok := parsed[filepath.Clean(root.Path)]; ok {
					legacy = true
				}
			}
		}
	}
	if requested != "" {
		for _, job := range c.Jobs {
			if job.Path == paths[0] && job.Name != requested {
				return nil, c, fmt.Errorf("%s is already named %s", paths[0], job.Name)
			}
			if job.Name == requested && job.Path != paths[0] {
				return nil, c, fmt.Errorf("backup name %s is already used", requested)
			}
		}
	}
	if legacy {
		if err := simplifyConfig(configPath, out); err != nil {
			return nil, c, err
		}
		var err error
		c, err = readConfig(configPath)
		if err != nil {
			return nil, c, err
		}
	}
	var selected []string
	for _, source := range paths {
		include, exclude := parsed[source].include, parsed[source].exclude
		found := false
		for _, job := range c.Jobs {
			if job.Path == source {
				if requested != "" && requested != job.Name {
					if !legacy || job.Name != generatedBackupName(source) {
						return nil, c, fmt.Errorf("%s is already named %s", source, job.Name)
					}
					for _, other := range c.Jobs {
						if other.Name == requested && other.Path != source {
							return nil, c, fmt.Errorf("backup name %s is already used", requested)
						}
					}
					if err := nameMigratedSource(configPath, source, requested); err != nil {
						return nil, c, err
					}
					var err error
					c, err = readConfig(configPath)
					if err != nil {
						return nil, c, err
					}
					job.Name = requested
				}
				selected = append(selected, job.Name)
				found = true
				break
			}
		}
		if found {
			if err := saveFileFilters(configPath, source, include, exclude); err != nil {
				return nil, c, err
			}
			var err error
			c, err = readConfig(configPath)
			if err != nil {
				return nil, c, err
			}
			continue
		}
		args := []string{source}
		if requested != "" {
			args = append(args, "--name", requested)
		}
		if err := addFilteredSource(configPath, args, include, exclude, out, log); err != nil {
			return nil, c, err
		}
		var err error
		c, err = readConfig(configPath)
		if err != nil {
			return nil, c, err
		}
		selected = append(selected, fileJobName(c, source))
	}
	return selected, c, nil
}

func fileJobName(c Config, source string) string {
	for _, job := range c.Jobs {
		if job.Path == source {
			return job.Name
		}
	}
	return ""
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
		// This is only candidate discovery. Both browse and restore read
		// the committed snapshot again in full before producing any output.
		match := errors.New("matched snapshot path")
		_, err := engine.VisitRestoreEntries(ctx, s, v, snap.ID, workers, func(page []model.Entry) error {
			for i := range page {
				if page[i].Path == selection {
					return match
				}
			}
			return ctx.Err()
		})
		if err != nil && err != match {
			return model.Snapshot{}, err
		}
		if err == match {
			if err := ctx.Err(); err != nil {
				return model.Snapshot{}, err
			}
			return snap, nil
		}
	}
	return model.Snapshot{}, errors.New("no matching snapshot found; run restore list to see available backups")
}
