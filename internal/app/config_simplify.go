package app

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"

	"gopkg.in/yaml.v3"
)

// simplifyConfig replaces grouped file jobs with independent path entries.
// Snapshot objects and cryptographic material are not changed. Old snapshots
// remain addressable by their IDs and are never deleted by the migration.
func simplifyConfig(configPath string, out io.Writer) error {
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	legacy := 0
	for _, job := range c.Jobs {
		if job.Database == nil && job.Capture == nil && job.Path == "" {
			legacy++
		}
	}
	if legacy == 0 {
		fmt.Fprintln(out, "File backups already use the path-based configuration.")
		return nil
	}
	seenPaths := make(map[string]bool)
	seenNames := make(map[string]bool)
	for _, job := range c.Jobs {
		if job.Path != "" {
			seenPaths[job.Path] = true
			seenNames[job.Name] = true
		}
		if job.Database != nil || job.Capture != nil {
			seenNames[job.Name] = true
		}
	}
	for _, job := range c.Jobs {
		if job.Path != "" || job.Database != nil || job.Capture != nil {
			continue
		}
		for _, root := range job.Roots {
			path := filepath.Clean(root.Path)
			name := generatedBackupName(path)
			if seenPaths[path] || seenNames[name] {
				return fmt.Errorf("cannot simplify duplicate source %s or backup name %s", path, name)
			}
			seenPaths[path], seenNames[name] = true, true
		}
	}
	converted := 0
	if err := editConfigYAML(configPath, func(config *yaml.Node) error {
		jobs := yamlField(config, "backups")
		if jobs == nil || jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		var result []*yaml.Node
		for _, job := range jobs.Content {
			roots := yamlField(job, "roots")
			if roots == nil {
				result = append(result, job)
				continue
			}
			if roots.Kind != yaml.SequenceNode {
				return errors.New("roots must be a YAML list")
			}
			retention := 0
			if field := yamlField(job, "retention_days"); field != nil {
				var err error
				retention, err = strconv.Atoi(field.Value)
				if err != nil {
					return err
				}
			}
			if retention > 0 {
				name := yamlField(job, "name")
				if name == nil {
					return errors.New("legacy backup has no name")
				}
				history := yamlField(config, "legacy_retention")
				if history == nil {
					history = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
					config.Content = append(config.Content, yamlScalar("legacy_retention"), history)
				}
				if history.Kind != yaml.MappingNode {
					return errors.New("legacy_retention must be a YAML mapping")
				}
				if existing := yamlField(history, name.Value); existing != nil {
					if existing.Value != strconv.Itoa(retention) {
						return fmt.Errorf("legacy retention for %s conflicts with the current backup", name.Value)
					}
				} else {
					history.Content = append(history.Content, yamlScalar(name.Value), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(retention)})
				}
			}
			for ri, root := range roots.Content {
				path := yamlField(root, "path")
				if path == nil {
					return errors.New("legacy backup root has no path")
				}
				entry := yamlMapping("path", filepath.Clean(path.Value))
				if alias := yamlField(root, "name"); alias != nil && alias.Value != defaultSourceName(path.Value) {
					entry.Content = append(entry.Content, yamlScalar("alias"), alias)
				}
				for _, key := range []string{"include", "exclude", "marker", "cautious"} {
					if field := yamlField(root, key); field != nil {
						entry.Content = append(entry.Content, yamlScalar(key), field)
					}
				}
				if retention == 0 {
					entry.Content = append(entry.Content, yamlScalar("keep_forever"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
				} else if retention != c.RetentionDays {
					entry.Content = append(entry.Content, yamlScalar("retention_days"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(retention)})
				}
				entry.HeadComment = root.HeadComment
				if ri == 0 && job.HeadComment != "" {
					entry.HeadComment = job.HeadComment + "\n" + entry.HeadComment
				}
				entry.LineComment = root.LineComment
				entry.FootComment = root.FootComment
				result = append(result, entry)
				converted++
			}
		}
		jobs.Content = result
		return nil
	}); err != nil {
		return err
	}
	if _, err := readConfig(configPath); err != nil {
		return fmt.Errorf("simplified configuration is invalid: %w", err)
	}
	fmt.Fprintf(out, "Simplified %d file backup group(s) into %d independent paths. Existing snapshots remain readable by ID.\n", legacy, converted)
	return nil
}
