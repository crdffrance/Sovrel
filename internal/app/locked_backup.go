package app

import (
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// PartialBackupError means the run saved restore points with source omissions.
type PartialBackupError struct {
	Transient, Denied    int64
	SkippedLockedFiles   int64
	SkippedSourceEntries int64
}

// Informational describes only transient source omissions. The caller still
// has a partial snapshot and must retain the skipped paths and count.
func (e PartialBackupError) Informational() bool { return e.omission() == "info" }

func (e PartialBackupError) omission() string {
	switch {
	case e.Denied > 0:
		return "access"
	case e.SkippedSourceEntries != e.Transient:
		return "other"
	case e.SkippedLockedFiles > 0:
		return "locked"
	case e.Transient > 0:
		return "info"
	}
	return ""
}

func (e PartialBackupError) OmittedEntries() int64 {
	return e.SkippedLockedFiles + e.SkippedSourceEntries
}

func (e PartialBackupError) Error() string {
	count, description := e.OmittedEntries(), "locked"
	if e.SkippedSourceEntries > 0 {
		description = "source"
	}
	word := "entries"
	if count == 1 {
		word = "entry"
	}
	return fmt.Sprintf("Partial backup saved. %d %s %s omitted.", count, description, word)
}

func runSkipLockedFilesConfig(path string, args []string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "on" && args[0] != "off") {
		return errors.New("use config skip-locked-files on|off")
	}
	if err := editConfigYAML(path, func(root *yaml.Node) error {
		const field = "skip_locked_files"
		setConfigScalar(root, field, fmt.Sprint(args[0] == "on"))
		yamlField(root, field).Tag = "!!bool"
		return nil
	}); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "Skipping locked files and folders is %s for this backup plan.\n", args[0])
	return err
}
