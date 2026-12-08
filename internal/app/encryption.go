package app

import (
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

func runEncryptionConfig(configPath string, args []string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "on" && args[0] != "off") {
		return errors.New("use config encryption on or config encryption off before initialization")
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if c.LocalVault == "" {
		return errors.New("local_vault must be configured before choosing encryption")
	}
	if _, err := os.Lstat(c.LocalVault); err == nil {
		return errors.New("encryption is fixed for this initialized repository; use a new empty repository prefix for another mode")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := editConfigYAML(configPath, func(root *yaml.Node) error {
		setConfigScalar(root, "encryption", args[0])
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintf(out, "New repository encryption: %s\n", args[0])
	return nil
}
