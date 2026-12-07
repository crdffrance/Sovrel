package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/parallel"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func openReplica(ctx context.Context, primary store.Store, config *store.Config) (*store.Replica, func(), error) {
	if config == nil {
		return nil, nil, errors.New("configure replica in config.yaml first")
	}
	cas, ok := primary.(store.CASStore)
	if !ok {
		return nil, nil, errors.New("primary repository lacks conditional locking")
	}
	destination, err := store.New(ctx, *config)
	if err != nil {
		return nil, nil, err
	}
	closeReplica := func() {
		if closer, ok := destination.(io.Closer); ok {
			_ = closer.Close()
		}
	}
	return store.NewReplica(cas, destination), closeReplica, nil
}

func runReplicaSync(ctx context.Context, configPath string, args []string, out io.Writer, journal *runLog) (err error) {
	if len(args) == 0 || args[0] != "sync" {
		return errors.New("use replica sync [--workers N]")
	}
	flags := flag.NewFlagSet("replica sync", flag.ContinueOnError)
	flags.SetOutput(journal.out)
	workers := parallel.DefaultWorkers
	if value := os.Getenv("SOVREL_WORKERS"); value != "" {
		workers, err = strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid SOVREL_WORKERS: %w", err)
		}
	}
	flags.IntVar(&workers, "workers", workers, "concurrent copy operations (1-16)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || workers < 1 || workers > 16 {
		return errors.New("replica sync requires --workers between 1 and 16")
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	journal.protect(c)
	if c.Replica == nil {
		return errors.New("configure replica in config.yaml first")
	}
	primary, err := store.New(ctx, c.Repository)
	if err != nil {
		return err
	}
	if closer, ok := primary.(io.Closer); ok {
		defer closer.Close()
	}
	r, closeReplica, err := openReplica(ctx, primary, c.Replica)
	if err != nil {
		return err
	}
	defer closeReplica()
	v, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return err
	}
	if err := vault.Validate(ctx, primary, v); err != nil {
		return err
	}
	release, err := acquire(ctx, primary, v, c.Host, "replica sync")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	cache := filepath.Join(c.CacheDir, v.Fingerprint())
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	journal.info("Verifying the primary repository before replication...")
	if err := maint.Verify(ctx, primary, v, cache, c.VerifyDays, true, workers); err != nil {
		return err
	}
	journal.info("Copying encrypted repository objects; committed snapshots are copied last...")
	count, err := r.Sync(ctx, workers)
	if err != nil {
		return err
	}
	if err := r.Ready(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Replica synchronized: %d encrypted objects checked; existing history is retained.\n", count)
	return err
}
