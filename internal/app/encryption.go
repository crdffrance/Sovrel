package app

import (
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/vault"
)

func runEncryptionConfig(configPath string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("use config encryption aes-256-gcm, xchacha20-poly1305 or off before initialization")
	}
	cipher, err := vault.NormalizeEncryption(args[0])
	if err != nil {
		return err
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
		setConfigScalar(root, "encryption", cipher)
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintf(out, "New repository encryption: %s\n", cipher)
	return nil
}
