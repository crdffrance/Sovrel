package app

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"reflect"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const DefaultReplicaPrefix = "sovrel-replica"

// AddReplica never switches the active configuration until the primary was
// verified and the new replica has read back the copy, including all commits.
func AddReplica(ctx context.Context, path string, request DesktopSetup, mode string, days int) (err error) {
	c, err := readConfig(path)
	if err != nil {
		return err
	}
	if c.Replica != nil {
		return errors.New("this plan already has a second copy")
	}
	if err = validateRootOperationState(c); err != nil {
		return err
	}
	dest, err := request.destination(request.Prefix)
	if err != nil {
		return err
	}
	if dest.LocalPath != "" && dest.Prefix == "" {
		dest.Prefix = DefaultReplicaPrefix
	}
	dest.ObjectLockDays = days
	dest.ObjectLockMode = mode
	sources := map[string]bool{}
	for _, j := range c.Jobs {
		for _, root := range j.Roots {
			if dest.Remote != nil && desktopPathInside(dest.Remote.ConfigFile, root.Path) {
				protected := false
				for _, d := range c.ProtectedPaths {
					if desktopPathInside(dest.Remote.ConfigFile, d) {
						protected = true
						break
					}
				}
				if !protected {
					return errors.New("keep the remote profile outside backed-up folders, or inside a protected directory")
				}
			}
			sources[root.Path] = true
		}
	}
	for _, p := range []string{c.Repository.LocalPath, c.CacheDir, filepath.Dir(path)} {
		if p != "" {
			sources[p] = true
		}
	}
	if err = checkDesktopSourceDestination(dest, sources); err != nil {
		return err
	}
	primary, err := store.OpenExisting(ctx, c.Repository)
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
	if err = vault.Validate(ctx, primary, v); err != nil {
		return err
	}
	lock, err := acquire(ctx, primary, v, c.Host, "replica sync", c.Repository)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.release()) }()
	return prepareConfigEdit(path, func(root *yaml.Node) error {
		if yamlField(root, "replica") != nil {
			return errors.New("a replica is already configured")
		}
		return setControl(root, "replica", dest)
	}, func(updated Config) error {
		proposed := updated.Replica
		updated.Replica = nil
		if proposed == nil || !reflect.DeepEqual(updated, c) {
			return errors.New("plan changed during replica setup, retry")
		}
		r, closeCopy, err := openReplica(ctx, primary, proposed)
		if err != nil {
			return err
		}
		defer closeCopy()
		return syncReplicaLocked(ctx, primary, r, v, c, 2, io.Discard, newRunLog(io.Discard))
	})
}
