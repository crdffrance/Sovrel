package app

import (
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// PartialBackupError means the run saved restore points with source omissions.
type PartialBackupError struct {
	SkippedLockedFiles   int64
	SkippedSourceEntries int64
}

func (e PartialBackupError) OmittedEntries() int64 {
	return e.SkippedLockedFiles + e.SkippedSourceEntries
}

func (e PartialBackupError) Error() string {
	if e.SkippedSourceEntries > 0 {
		count := e.OmittedEntries()
		word := "entries"
		if count == 1 {
			word = "entry"
		}
		return fmt.Sprintf("Partial backup saved. %d source %s omitted.", count, word)
	}
	return fmt.Sprintf("Partial backup saved. %d locked file%s omitted.", e.SkippedLockedFiles, pluralSuffix(e.SkippedLockedFiles))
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
	_, err := fmt.Fprintf(out, "Skipping locked files is %s for this backup plan.\n", args[0])
	return err
}
