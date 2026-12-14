package app

import (
	"context"
	"errors"
	"fmt"
	"io"

	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func runPhraseEnrollment(ctx context.Context, configPath string, out io.Writer) (err error) {
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if err := validateRootOperationState(c); err != nil {
		return err
	}
	if c.SecretMode != "phrase" {
		return errors.New("this plan has no secret phrase; use the recovery kit")
	}
	primary, err := store.New(ctx, c.Repository)
	if err != nil {
		return err
	}
	if closer, ok := primary.(io.Closer); ok {
		defer closer.Close()
	}
	v, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return err
	}
	if err := vault.Validate(ctx, primary, v); err != nil {
		return err
	}
	lock, err := acquire(ctx, primary, v, c.Host, "enable phrase recovery", c.Repository)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.release()) }()
	var destination store.Store = primary
	if c.Replica != nil {
		var replica *store.Replica
		var closeReplica func()
		replica, closeReplica, err = openReplica(ctx, primary, c.Replica)
		if err != nil {
			return err
		}
		defer closeReplica()
		destination = replica
	}
	if err := vault.EnsurePhraseRecovery(ctx, destination, c.LocalVault, c.SecretFile); err != nil {
		return err
	}
	fmt.Fprintln(out, "Recovery by the existing secret phrase is ready. Keep the recovery kit as an additional method.")
	return nil
}
