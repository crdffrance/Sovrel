package app

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	ds "github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/durable"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
)

func runSource(configPath string, args []string, out, log io.Writer) error {
	if len(args) == 0 {
		return errors.New("use source add PATH, source remove PATH, source exclude PATH, or source list")
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return errors.New("source list does not accept arguments")
		}
		c, err := readConfig(configPath)
		if err != nil {
			return err
		}
		for _, job := range restoreCatalog(configPath, c) {
			for _, root := range job.Roots {
				fmt.Fprintf(out, "%s\t%s\t%s\n", job.Name, root.Name, root.Path)
			}
		}
		return nil
	case "add":
		return addSource(configPath, args[1:], out, log)
	case "remove":
		return removeSource(configPath, args[1:], out, log)
	case "exclude":
		return excludeSource(configPath, args[1:], out, log)
	default:
		return fmt.Errorf("unknown source command %q", args[0])
	}
}

func removeSource(configPath string, args []string, out, log io.Writer) error {
	path := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		path, args = args[0], args[1:]
	}
	f := flag.NewFlagSet("source remove", flag.ContinueOnError)
	f.SetOutput(log)
	jobName := f.String("job", "", "backup job containing the source")
	if err := f.Parse(args); err != nil {
		return err
	}
	if path == "" && f.NArg() == 1 {
		path = f.Arg(0)
	} else if f.NArg() != 0 || path == "" {
		return errors.New("source remove requires one configured directory")
	}
	if !filepath.IsAbs(path) {
		return errors.New("source path must be absolute")
	}
	path = filepath.Clean(path)
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	var matches []string
	for _, job := range c.Jobs {
		if *jobName != "" && job.Name != *jobName {
			continue
		}
		for _, root := range job.Roots {
			if filepath.Clean(root.Path) == path {
				matches = append(matches, job.Name)
			}
		}
	}
	if len(matches) == 0 {
		return fmt.Errorf("%s is not a configured source; use backup list", path)
	}
	if len(matches) > 1 {
		return fmt.Errorf("%s is in several jobs; specify --job NAME", path)
	}
	selected := matches[0]
	last := false
	if err := editConfigYAML(configPath, func(config *yaml.Node) error {
		jobs := yamlField(config, "backups")
		if jobs == nil || jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		for ji, job := range jobs.Content {
			if field := yamlField(job, "path"); field != nil && filepath.Clean(field.Value) == path {
				jobs.Content = append(jobs.Content[:ji], jobs.Content[ji+1:]...)
				last = true
				return nil
			}
			if name := yamlField(job, "name"); name == nil || name.Value != selected {
				continue
			}
			roots := yamlField(job, "roots")
			if roots == nil || roots.Kind != yaml.SequenceNode {
				return errors.New("selected job has no YAML roots list")
			}
			for ri, root := range roots.Content {
				if field := yamlField(root, "path"); field != nil && filepath.Clean(field.Value) == path {
					roots.Content = append(roots.Content[:ri], roots.Content[ri+1:]...)
					if len(roots.Content) == 0 {
						jobs.Content = append(jobs.Content[:ji], jobs.Content[ji+1:]...)
						last = true
					}
					return nil
				}
			}
		}
		return errors.New("source changed while editing; retry")
	}); err != nil {
		return err
	}
	if last {
		fmt.Fprintf(out, "Removed %s and backup %s. Its existing snapshots remain available.\n", path, selected)
	} else {
		fmt.Fprintf(out, "Removed %s from backup %s. Existing snapshots remain available until retention expires.\n", path, selected)
	}
	return nil
}

func sourceContains(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// SaveSourceExclusions updates one source, preserving other roots and
// rejecting stale editor state or an ambiguous source.
func SaveSourceExclusions(configPath string, source DesktopSource, patterns []string) error {
	for _, pattern := range patterns {
		if !fs.ValidPath(pattern) || pattern == "." || !ds.ValidatePattern(pattern) {
			return fmt.Errorf("invalid relative exclusion pattern %q", pattern)
		}
	}
	return editConfigYAML(configPath, func(config *yaml.Node) error {
		jobs := yamlField(config, "backups")
		if jobs == nil || jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		var matches []*yaml.Node
		for _, job := range jobs.Content {
			if field := yamlField(job, "path"); field != nil && filepath.Clean(field.Value) == filepath.Clean(source.Path) {
				matches = append(matches, job)
				continue
			}
			if name := yamlField(job, "name"); name == nil || name.Value != source.Job {
				continue
			}
			roots := yamlField(job, "roots")
			if roots == nil || roots.Kind != yaml.SequenceNode {
				continue
			}
			for _, root := range roots.Content {
				name, field := yamlField(root, "name"), yamlField(root, "path")
				if name != nil && name.Value == source.Root && field != nil && filepath.Clean(field.Value) == filepath.Clean(source.Path) {
					matches = append(matches, root)
				}
			}
		}
		if len(matches) != 1 {
			return errors.New("source changed while editing; retry")
		}
		target := matches[0]
		var prior []string
		if old := yamlField(target, "exclude"); old != nil {
			if old.Kind != yaml.SequenceNode || old.Decode(&prior) != nil {
				return errors.New("source exclusions must be a YAML list")
			}
		}
		if !slices.Equal(prior, source.Exclude) {
			return errors.New("exclusions changed while editing; reopen the plan")
		}
		removeConfigField(target, "exclude")
		if len(patterns) == 0 {
			return nil
		}
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, p := range patterns {
			seq.Content = append(seq.Content, yamlScalar(p))
		}
		target.Content = append(target.Content, yamlScalar("exclude"), seq)
		return nil
	})
}

func excludeSource(configPath string, args []string, out, log io.Writer) error {
	pattern := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pattern, args = args[0], args[1:]
	}
	f := flag.NewFlagSet("source exclude", flag.ContinueOnError)
	f.SetOutput(log)
	jobName := f.String("job", "", "backup job containing the source")
	rootName := f.String("name", "", "source name")
	if err := f.Parse(args); err != nil {
		return err
	}
	if pattern == "" && f.NArg() == 1 {
		pattern = f.Arg(0)
	} else if f.NArg() != 0 || pattern == "" {
		return errors.New("source exclude requires one path or relative pattern")
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	type candidate struct {
		job, root, path string
		excluded        []string
	}
	var matches []candidate
	for _, job := range c.Jobs {
		if job.Capture != nil || job.Database != nil || (*jobName != "" && job.Name != *jobName) {
			continue
		}
		for _, root := range job.Roots {
			if *rootName != "" && root.Name != *rootName {
				continue
			}
			if filepath.IsAbs(pattern) && !sourceContains(root.Path, pattern) {
				continue
			}
			matches = append(matches, candidate{job.Name, root.Name, root.Path, root.Exclude})
		}
	}
	if len(matches) == 0 {
		return errors.New("no configured source contains that path")
	}
	if len(matches) != 1 {
		return errors.New("several sources match; specify --job NAME and --name SOURCE")
	}
	selected := matches[0]
	if filepath.IsAbs(pattern) {
		rel, err := filepath.Rel(selected.path, pattern)
		if err != nil {
			return err
		}
		pattern = filepath.ToSlash(rel)
	}
	pattern = strings.TrimSuffix(pattern, "/")
	if !fs.ValidPath(pattern) || pattern == "." || !ds.ValidatePattern(pattern) {
		return fmt.Errorf("invalid relative exclusion pattern %q", pattern)
	}
	for _, existing := range selected.excluded {
		if existing == pattern {
			fmt.Fprintf(out, "Already excluded %s from %s/%s.\n", pattern, selected.job, selected.root)
			return nil
		}
	}
	if err := SaveSourceExclusions(configPath, DesktopSource{Job: selected.job, Root: selected.root, Path: selected.path, Exclude: selected.excluded}, append(slices.Clone(selected.excluded), pattern)); err != nil {
		return err
	}
	fmt.Fprintf(out, "Excluded %s from %s/%s.\n", pattern, selected.job, selected.root)
	return nil
}

func execAccessCheck(user, access, path string) error {
	return exec.Command("/usr/sbin/runuser", "-u", user, "--", "/usr/bin/test", access, path).Run()
}

func defaultSourceName(path string) string {
	name := filepath.Base(path)
	if path == string(filepath.Separator) {
		return "root"
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r) {
			return r
		}
		return '-'
	}, name)
	name = strings.Trim(name, ".-")
	if !nameOK(name) {
		return "files"
	}
	return name
}

func addSource(configPath string, args []string, out, log io.Writer) error {
	return addFilteredSource(configPath, args, nil, nil, out, log)
}
func addFilteredSource(configPath string, args []string, include, exclude []string, out, log io.Writer) error {
	// The daemon never needs this lock to read, scan or back up. Serialize
	// local additions with policy publication, including the YAML commit.
	if _, err := os.Lstat(readRecordPath(configPath + ".console")); os.IsNotExist(err) {
		return addLocalFolder(configPath, args, include, exclude, false, out, log)
	} else if err != nil {
		return err
	}
	return withPlanWriter(configPath, func() error {
		return addLocalFolder(configPath, args, include, exclude, true, out, log)
	})
}

func addLocalFolder(configPath string, args []string, include, exclude []string, paired bool, out, log io.Writer) error {
	path := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		path, args = args[0], args[1:]
	}
	f := flag.NewFlagSet("source add", flag.ContinueOnError)
	f.SetOutput(log)
	jobName := f.String("job", "", "backup job to extend or create")
	rootName := f.String("name", "", "name for this source inside the job")
	if err := f.Parse(args); err != nil {
		return err
	}
	if path == "" && f.NArg() == 1 {
		path = f.Arg(0)
	} else if f.NArg() != 0 {
		return errors.New("source add requires exactly one directory")
	}
	if !filepath.IsAbs(path) {
		return errors.New("source path must be absolute")
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("source path must be a directory")
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if c.Repository.LocalPath != "" && (path == c.Repository.LocalPath || strings.HasPrefix(path, c.Repository.LocalPath+string(filepath.Separator))) {
		return errors.New("source cannot be inside the local repository")
	}
	if path == c.CacheDir || strings.HasPrefix(path, c.CacheDir+string(filepath.Separator)) {
		return errors.New("source cannot be inside the cache")
	}
	if *jobName == "" {
		for _, job := range c.Jobs {
			for _, root := range job.Roots {
				if filepath.Clean(root.Path) == path {
					if paired && *rootName == "" && len(include) == 0 && len(exclude) == 0 {
						if err := confirmExistingFolder(configPath, c, path, out); err != nil {
							return fmt.Errorf("folder already configured, review local console permissions: %w", err)
						}
					}
					fmt.Fprintf(out, "%s is already configured as %s.\n", path, job.Name)
					return nil
				}
			}
		}
		if *rootName != "" && !nameOK(*rootName) {
			return errors.New("invalid backup name")
		}
		name := *rootName
		if name == "" {
			name = generatedBackupName(path)
		}
		for _, job := range c.Jobs {
			if job.Name == name {
				return fmt.Errorf("backup name %s is already used; choose another with --name", name)
			}
		}
		if err := appendFileBackupYAML(configPath, path, *rootName, include, exclude); err != nil {
			return err
		}
		if paired {
			reportFolderApproval(configPath, c, folderJob(c, path, name, include, exclude), out, log)
		}
		fmt.Fprintf(out, "Added %s as backup %s.\n", path, name)
		return warnSourceAccess(path, log)
	}
	if !nameOK(*jobName) {
		return errors.New("invalid job name")
	}
	autoName := *rootName == ""
	if *rootName == "" {
		*rootName = defaultSourceName(path)
	}
	if !nameOK(*rootName) {
		return errors.New("invalid source name")
	}
	for _, job := range c.Jobs {
		for _, root := range job.Roots {
			if filepath.Clean(root.Path) == path && job.Name != *jobName {
				return fmt.Errorf("%s is already in backup %s; use that job", path, job.Name)
			}
		}
	}
	for _, job := range c.Jobs {
		if job.Name != *jobName {
			continue
		}
		if job.Capture != nil {
			return errors.New("choose a folder job")
		}
		if job.Database != nil {
			return fmt.Errorf("%s is a database job; choose a file job", *jobName)
		}
		if job.Path != "" {
			return fmt.Errorf("%s already backs up one path; omit --job to add an independent backup", *jobName)
		}
		for _, root := range job.Roots {
			if filepath.Clean(root.Path) == path {
				fmt.Fprintf(out, "%s is already in backup %s as %s.\n", path, *jobName, root.Name)
				return nil
			}
			if root.Name == *rootName && !autoName {
				return fmt.Errorf("source name %q already exists in job %s; use --name", *rootName, *jobName)
			}
		}
		if autoName {
			base := *rootName
			for suffix := 2; ; suffix++ {
				used := false
				for _, root := range job.Roots {
					if root.Name == *rootName {
						used = true
						break
					}
				}
				if !used {
					break
				}
				*rootName = fmt.Sprintf("%s-%d", base, suffix)
			}
		}
	}
	if err := appendSourceYAML(configPath, *jobName, *rootName, path); err != nil {
		return err
	}
	if paired {
		reportFolderApproval(configPath, c, model.Job{Name: *jobName, RetentionDays: 30, Roots: []model.Root{{Name: *rootName, Path: path}}}, out, log)
	}
	fmt.Fprintf(out, "Added %s to backup %s as %s.\n", path, *jobName, *rootName)
	return warnSourceAccess(path, log)
}

func warnSourceAccess(path string, log io.Writer) error {
	if layout, err := installedSetupLayout(); err == nil && layout.user != "" {
		for _, access := range []string{"-r", "-x"} {
			if err := execAccessCheck(layout.user, access, path); err != nil {
				fmt.Fprintf(log, "Warning: scheduled backups run as %s, which cannot access %s. Run the backup as an account with access or grant the required permissions.\n", layout.user, path)
				break
			}
		}
	}
	return nil
}

func appendFileBackupYAML(configPath, source, name string, include, exclude []string) error {
	return editConfigYAML(configPath, func(root *yaml.Node) error {
		jobs := yamlField(root, "backups")
		if jobs == nil {
			jobs = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			root.Content = append(root.Content, yamlScalar("backups"), jobs)
		}
		if jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		entry := yamlMapping("path", source)
		if name != "" {
			entry.Content = append(entry.Content, yamlScalar("name"), yamlScalar(name))
		}
		for _, filter := range []struct {
			key      string
			patterns []string
		}{{"include", include}, {"exclude", exclude}} {
			if len(filter.patterns) == 0 {
				continue
			}
			list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			for _, pattern := range filter.patterns {
				list.Content = append(list.Content, yamlScalar(pattern))
			}
			entry.Content = append(entry.Content, yamlScalar(filter.key), list)
		}
		jobs.Content = append(jobs.Content, entry)
		return nil
	})
}

func yamlScalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func yamlMapping(values ...string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i < len(values); i += 2 {
		node.Content = append(node.Content, yamlScalar(values[i]), yamlScalar(values[i+1]))
	}
	return node
}

func yamlField(node *yaml.Node, name string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == name {
			return node.Content[i+1]
		}
	}
	return nil
}

func setConfigScalar(root *yaml.Node, name, value string) {
	field := yamlField(root, name)
	if field == nil {
		root.Content = append(root.Content, yamlScalar(name), yamlScalar(value))
		return
	}
	field.Kind = yaml.ScalarNode
	field.Tag = "!!str"
	field.Value = value
}

func appendSourceYAML(path, jobName, rootName, source string) error {
	return editConfigYAML(path, func(root *yaml.Node) error {
		jobs := yamlField(root, "backups")
		if jobs == nil {
			jobs = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			root.Content = append(root.Content, yamlScalar("backups"), jobs)
		}
		if jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		newRoot := yamlMapping("name", rootName, "path", source)
		var selected *yaml.Node
		for _, job := range jobs.Content {
			if field := yamlField(job, "name"); field != nil && field.Value == jobName {
				selected = job
				break
			}
		}
		if selected == nil {
			selected = yamlMapping("name", jobName)
			selected.Content = append(selected.Content, yamlScalar("retention_days"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "30"})
			selected.Content = append(selected.Content, yamlScalar("roots"), &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{newRoot}})
			jobs.Content = append(jobs.Content, selected)
		} else {
			roots := yamlField(selected, "roots")
			if roots == nil || roots.Kind != yaml.SequenceNode {
				return errors.New("selected job has no YAML roots list")
			}
			roots.Content = append(roots.Content, newRoot)
		}
		return nil
	})
}

func editConfigYAML(path string, mutate func(*yaml.Node) error) error {
	return prepareConfigEdit(path, mutate, nil)
}
func prepareConfigEdit(path string, mutate func(*yaml.Node) error, before func(Config) error) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("configuration must be a regular file")
	}
	input, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(input, &doc); err != nil {
		return err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("configuration must contain one YAML mapping")
	}
	if err := mutate(doc.Content[0]); err != nil {
		return err
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".sovrel-config-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(output.Bytes()); err != nil {
		temp.Close()
		return err
	}
	if err = privatefile.Preserve(path, info, temp); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	updated, err := readConfig(temp.Name())
	if err != nil {
		return fmt.Errorf("updated configuration is invalid: %w", err)
	}
	if before != nil {
		if err = before(updated); err != nil {
			return err
		}
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) || !info.ModTime().Equal(current.ModTime()) || info.Size() != current.Size() {
		return errors.New("configuration changed while editing; retry")
	}
	if err = os.Rename(temp.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return durable.SyncDirectory(dir)
}
