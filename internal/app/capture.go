package app

import (
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/capture"
	"sovrel.local/sovrel/internal/model"
)

func configureCapture(path string, args []string, out io.Writer) error {
	c, e := readConfig(path)
	if e != nil {
		return e
	}
	if len(args) == 1 && args[0] == "list" {
		for _, job := range c.Jobs {
			if job.Capture != nil {
				fmt.Fprintf(out, "%s\t%s\t%q\n", job.Name, job.Capture.Kind, job.Capture.Source)
			}
		}
		return nil
	}
	if len(args) < 2 || !nameOK(args[1]) || !(args[0] == "add" && (len(args) == 3 || len(args) == 4) || args[0] == "remove" && len(args) == 2) {
		return errors.New("use capture add NAME KIND [SOURCE], capture list or capture remove NAME")
	}
	return editConfigYAML(path, func(root *yaml.Node) error {
		jobs := yamlField(root, "backups")
		if jobs == nil {
			jobs = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			root.Content = append(root.Content, yamlScalar("backups"), jobs)
		}
		if jobs.Kind != yaml.SequenceNode {
			return errors.New("backups must be a YAML list")
		}
		for i, node := range jobs.Content {
			if f := yamlField(node, "name"); f != nil && f.Value == args[1] {
				if args[0] == "remove" && yamlField(node, "capture") != nil {
					jobs.Content = append(jobs.Content[:i], jobs.Content[i+1:]...)
					return nil
				}
				return errors.New("name belongs to an existing backup")
			}
		}
		if args[0] == "remove" {
			return errors.New("capture job not found")
		}
		spec := model.Capture{Kind: args[2]}
		if len(args) == 4 {
			spec.Source = args[3]
		}
		if err := capture.Validate(spec); err != nil {
			return err
		}
		var job yaml.Node
		if err := job.Encode(map[string]any{"name": args[1], "retention_days": c.RetentionDays, "capture": spec}); err != nil {
			return err
		}
		jobs.Content = append(jobs.Content, &job)
		return nil
	})
}
