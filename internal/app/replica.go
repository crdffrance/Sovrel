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
	if err := checkDestinationSpace(ctx, destination); err != nil {
		closeReplica()
		return nil, nil, err
	}
	return store.NewReplica(cas, destination), closeReplica, nil
}

func runReplica(ctx context.Context, configPath string, args []string, out io.Writer, journal *runLog) (err error) {
	if len(args) > 0 && (args[0] == "add-remote" || args[0] == "test-remote") {
		f := flag.NewFlagSet("replica "+args[0], flag.ContinueOnError)
		f.SetOutput(journal.out)
		var r DesktopSetup
		f.StringVar(&r.RepositoryType, "provider", "", "sftp, webdav, drive, onedrive or b2")
		f.StringVar(&r.RemoteProfile, "profile", "", "private rclone profile")
		f.StringVar(&r.RemoteCA, "ca-file", "", "optional WebDAV CA certificate")
		f.StringVar(&r.Prefix, "prefix", "", "dedicated remote folder")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		dest, err := r.destination(r.Prefix)
		if err != nil {
			return err
		}
		if f.NArg() != 0 || dest.Remote == nil {
			return errors.New("use --provider, --profile and --prefix")
		}
		if args[0] == "test-remote" {
			if err = store.CheckAccess(ctx, dest); err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, "Remote profile has read access. No files were written.")
			return err
		}
		if err = AddReplica(ctx, configPath, r, "", 0); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "Second copy verified and enabled.")
		return err
	}
	if len(args) == 0 || (args[0] != "sync" && args[0] != "verify") {
		return errors.New("use replica sync or replica verify")
	}
	verify := args[0] == "verify"
	flags := flag.NewFlagSet("replica "+args[0], flag.ContinueOnError)
	flags.SetOutput(journal.out)
	workers := parallel.DefaultWorkers
	if value := os.Getenv("SOVREL_WORKERS"); value != "" {
		workers, err = strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid SOVREL_WORKERS: %w", err)
		}
	}
	flags.IntVar(&workers, "workers", workers, "concurrent repository operations (1-16)")
	var expected string
	if verify {
		flags.StringVar(&expected, "expect", "", "require this committed snapshot in the replica")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || workers < 1 || workers > 16 {
		return fmt.Errorf("replica %s requires --workers between 1 and 16", args[0])
	}
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if err := validateRootOperationState(c); err != nil {
		return err
	}
	journal.protect(c)
	if c.Replica == nil {
		return errors.New("configure replica in config.yaml first")
	}
	if verify {
		return verifyReplica(ctx, c, expected, workers, out, journal)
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
	lock, err := acquire(ctx, primary, v, c.Host, "replica sync", c.Repository)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.release()) }()
	return syncReplicaLocked(ctx, primary, r, v, c, workers, out, journal)
}
func syncReplicaLocked(ctx context.Context, primary store.Store, r *store.Replica, v *vault.Vault, c Config, workers int, out io.Writer, journal *runLog) error {
	cache := filepath.Join(c.CacheDir, v.Fingerprint())
	if err := os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	journal.info("Verifying the primary repository before replication...")
	if err := maint.Verify(ctx, primary, v, cache, c.VerifyDays, true, workers); err != nil {
		return err
	}
	journal.info("Copying repository objects; committed snapshots are copied last...")
	count, err := r.Sync(ctx, workers)
	if err != nil {
		return err
	}
	if err := r.Ready(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Replica synchronized: %d objects checked; existing history is retained.\n", count)
	return err
}

func verifyReplica(ctx context.Context, c Config, expected string, workers int, out io.Writer, journal *runLog) error {
	s, err := store.OpenReadOnly(ctx, *c.Replica)
	if err != nil {
		return err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	v, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return err
	}
	if err := vault.Validate(ctx, s, v); err != nil {
		return err
	}
	journal.info("Verifying committed snapshots and data on the replica...")
	snapshots, packs, err := maint.VerifyReplica(ctx, s, v, expected, workers)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Replica verified: %d snapshot(s), %d pack(s).\n", snapshots, packs)
	return err
}
