package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func SetRecoveryChecks(path string, autoRepair, checkPhrase bool) error {
	return editConfigYAML(path, func(root *yaml.Node) error {
		if err := setControl(root, "auto_repair", autoRepair); err != nil {
			return err
		}
		return setControl(root, "check_recovery_phrase", checkPhrase)
	})
}

func recoverObjects(ctx context.Context, c Config, s store.Store, v *vault.Vault, cache string, workers int, apply bool, lock *repositoryLock, j *runLog) (int, error) {
	if c.Replica == nil || lock == nil {
		return 0, errors.New("repair requires a second copy and a locked primary")
	}
	cas, ok := s.(store.CASStore)
	if !ok {
		return 0, errors.New("repair requires conditional writes")
	}
	copyStore, err := store.OpenReadOnly(ctx, *c.Replica)
	if err != nil {
		return 0, err
	}
	if closer, ok := copyStore.(io.Closer); ok {
		defer closer.Close()
	}
	j.info("Checking the primary and authenticating replacements from the second copy...")
	count, err := maint.Repair(ctx, cas, copyStore, v, cache, workers, apply, func() error { return lock.useReconnectedStore(ctx, cas) }, fileProgressLog(ctx, j, PhaseVerify, "Repair scan", "packs"))
	if err != nil {
		return count, fmt.Errorf("repair stopped after %d object(s): %w", count, err)
	}
	if apply {
		j.info("Repaired %d object(s). Verifying the primary in full...", count)
	} else {
		j.info("Repair preview: %d object(s) can be recovered. No data replaced.", count)
	}
	return count, nil
}

// Re-open without the local vault or index. Never enroll or rewrite recovery
// material while testing it. Full disaster drills also work without a primary.
func testRecoveryAccess(ctx context.Context, c Config, identity, fingerprint, phraseFile string, replica, full bool, workers int, j *runLog) (err error) {
	repo := c.Repository
	if replica {
		if c.Replica == nil {
			return errors.New("no second copy is configured")
		}
		repo = *c.Replica
	}
	s, err := store.OpenReadOnly(ctx, repo)
	if err != nil {
		return err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	var v *vault.Vault
	if identity != "" {
		v, err = vault.Recover(ctx, s, identity, fingerprint)
	} else {
		if phraseFile == "" {
			if c.SecretMode != "phrase" {
				return errors.New("supply the original recovery identity and fingerprint or a recovery phrase file")
			}
			phraseFile = c.SecretFile
		}
		v, err = vault.RecoverWithPhraseFile(ctx, s, phraseFile)
	}
	if err != nil {
		return fmt.Errorf("independent recovery: %w", err)
	}
	if err = vault.Validate(ctx, s, v); err != nil {
		return err
	}
	if !full {
		local, err := vault.Load(c.LocalVault, c.SecretFile)
		if err != nil {
			return err
		}
		if v.Fingerprint() != local.Fingerprint() || v.ID("recovery-check", nil) != local.ID("recovery-check", nil) {
			return errors.New("recovery does not match the local vault")
		}
		j.success("Recovery phrase verified independently.")
		return writeSummary(c, "phrase-tested", time.Now())
	}
	return isolatedRestore(ctx, s, v, c, workers, replica, func(job, id string, t time.Duration) {
		j.success("Recovered %s without the local vault in %s (%s).", job, t.Round(time.Millisecond), id)
	})
}

func isolatedRestore(ctx context.Context, s store.Store, v *vault.Vault, c Config, workers int, replica bool, report func(string, string, time.Duration)) (err error) {
	temp, err := os.MkdirTemp("", "sovrel-recovery-test-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(temp)) }()
	if err = privatefile.Restrict(temp, 0700); err != nil {
		return err
	}
	if err = maint.RestoreDrill(drillProgress(ctx), s, v, temp, c.Host, c.Jobs, workers, nil, report); err != nil {
		return fmt.Errorf("independent restore: %w", err)
	}
	key := "independent-test"
	if replica {
		key = "replica-test"
	}
	// A lost machine may have no local status directory.
	if _, e := os.Lstat(c.CacheDir); errors.Is(e, os.ErrNotExist) {
		return nil
	}
	return writeSummary(c, key, time.Now())
}
