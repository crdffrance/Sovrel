package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func runSecretConvert(ctx context.Context, configPath string, input io.Reader, out io.Writer) (err error) {
	if configPath == "/etc/sovrel/config.yaml" && os.Geteuid() != 0 {
		return errors.New("run as root: sudo sovrel secret convert")
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if c.LocalVault == "" || c.SecretFile == "" {
		return errors.New("local_vault and secret_file are required")
	}
	before, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return err
	}
	prompt := setupPrompt{in: bufio.NewReader(input), out: out}
	if f, ok := input.(*os.File); ok && f.Fd() == os.Stdin.Fd() {
		if info, e := f.Stat(); e == nil && info.Mode()&os.ModeCharDevice != 0 {
			prompt.hideSecrets = true
		}
	}
	fmt.Fprintln(out, "This phrase will unlock the local vault and allow recovery on another computer. Keep it private and available to the backup account.")
	phrase, err := prompt.passphrase()
	if err != nil {
		return err
	}
	defer clear(phrase)
	s, err := store.New(ctx, c.Repository)
	if err != nil {
		return err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	if err = vault.Validate(ctx, s, before); err != nil {
		return err
	}
	lock, err := acquire(ctx, s, before, c.Host, "secret convert", c.Repository)
	if err != nil {
		return err
	}
	defer func() {
		if e := lock.release(); e != nil {
			err = errors.Join(err, fmt.Errorf("release repository lock: %w", e))
		}
	}()
	current, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return err
	}
	if current.Fingerprint() != before.Fingerprint() {
		return errors.New("local repository identity changed before conversion")
	}
	converted, err := vault.ConvertSecret(c.LocalVault, c.SecretFile, phrase)
	if err != nil {
		return err
	}
	if converted.Fingerprint() != before.Fingerprint() {
		return errors.New("repository fingerprint changed during conversion")
	}
	if err = vault.Validate(ctx, s, converted); err != nil {
		return err
	}
	if err = vault.EnsurePhraseRecovery(ctx, s, c.LocalVault, c.SecretFile); err != nil {
		return fmt.Errorf("enable recovery by phrase: %w", err)
	}
	if c.SecretMode != "phrase" {
		if err = editConfigYAML(configPath, func(root *yaml.Node) error {
			field := yamlField(root, "secret_mode")
			if field == nil {
				root.Content = append(root.Content, yamlScalar("secret_mode"), yamlScalar("phrase"))
			} else {
				field.Tag = "!!str"
				field.Value = "phrase"
			}
			return nil
		}); err != nil {
			return fmt.Errorf("local secret converted; update secret_mode in configuration by retrying secret convert: %w", err)
		}
	}
	fmt.Fprintf(out, "Repository phrase enabled for local and offline recovery. Fingerprint: %s\nExisting snapshots remain readable; keep the recovery kit as another method.\n", converted.Fingerprint())
	return nil
}
