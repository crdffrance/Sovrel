package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func (request DesktopSetup) destination(prefix string) (store.Config, error) {
	c := store.Config{Prefix: strings.TrimSpace(prefix)}
	switch request.RepositoryType {
	case "s3":
		c.Bucket, c.Region, c.Endpoint = strings.TrimSpace(request.Bucket), strings.TrimSpace(request.Region), strings.TrimSpace(request.Endpoint)
		c.AccessKeyID, c.SecretAccessKey = strings.TrimSpace(request.AccessKeyID), request.SecretAccessKey
		if c.Bucket == "" || c.Region == "" || c.AccessKeyID == "" || c.SecretAccessKey == "" {
			return c, errors.New("enter the S3 bucket, region, access key ID and secret key")
		}
		if c.Endpoint != "" && !strings.HasPrefix(c.Endpoint, "https://") {
			return c, errors.New("S3 endpoint must use HTTPS")
		}
		c.PathStyle = c.Endpoint != ""
	case "local":
		if !filepath.IsAbs(request.LocalPath) {
			return c, errors.New("choose an absolute destination folder")
		}
		c.LocalPath = filepath.Clean(request.LocalPath)
	case "smb":
		if strings.TrimSpace(request.SMBShare) == "" || strings.TrimSpace(request.SMBUser) == "" || request.SMBPassword == "" {
			return c, errors.New("enter the SMB share, username and password")
		}
		settings := store.SMBConfig{Share: request.SMBShare, Username: request.SMBUser, Password: request.SMBPassword, Domain: request.SMBDomain}
		settings, folder, err := settings.Normalize()
		if err != nil {
			return c, err
		}
		c.SMB = &settings
		if folder != "" {
			if c.Prefix == "" {
				c.Prefix = folder
			} else {
				c.Prefix = folder + "/" + c.Prefix
			}
		}
	default:
		return c, errors.New("choose a local folder, S3 bucket or SMB share")
	}
	return c, nil
}

func desktopPathInside(path, parent string) bool {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if resolved, err := filepath.EvalSymlinks(parent); err == nil {
		parent = resolved
	}
	relative, err := filepath.Rel(parent, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func checkDesktopSourceDestination(repository store.Config, sources map[string]bool) error {
	if repository.LocalPath != "" {
		for source := range sources {
			if desktopPathInside(source, repository.LocalPath) || desktopPathInside(repository.LocalPath, source) {
				return errors.New("choose a destination outside the folders being backed up")
			}
		}
	}
	return nil
}

// DesktopDestinationInputError describes invalid local form values.
type DesktopDestinationInputError struct{ error }

// TestDesktopDestination checks the destination before any configuration or
// recovery keys are written. Recovery opens the original destination read-only.
func TestDesktopDestination(ctx context.Context, request DesktopSetup) error {
	repository, err := request.destination(request.Prefix)
	if err != nil {
		return DesktopDestinationInputError{err}
	}
	sources := make(map[string]bool, len(request.Sources)+1)
	for _, source := range request.Sources {
		sources[source] = true
	}
	if request.Source != "" {
		sources[request.Source] = true
	}
	if err := checkDesktopSourceDestination(repository, sources); err != nil {
		return DesktopDestinationInputError{err}
	}
	if request.Recover {
		return store.CheckAccess(ctx, repository)
	}
	return store.CheckBackupAccess(ctx, repository)
}

// DesktopHistory accesses either a configured plan or an offline recovery kit.
// Open a fresh connection per request so navigating away can cancel its reads.
type DesktopHistory struct {
	ConfigPath string
	Recovery   *DesktopSetup
}

func (h DesktopHistory) open(ctx context.Context) (store.Store, *vault.Vault, Config, func(), error) {
	var c Config
	var err error
	if h.Recovery == nil {
		c, err = readConfig(h.ConfigPath)
	} else {
		c.Repository, err = h.Recovery.destination(h.Recovery.Prefix)
	}
	if err != nil {
		return nil, nil, c, nil, err
	}
	s, err := store.OpenExisting(ctx, c.Repository)
	if err != nil {
		return nil, nil, c, nil, err
	}
	close := func() {
		if closer, ok := s.(io.Closer); ok {
			_ = closer.Close()
		}
	}
	var v *vault.Vault
	if h.Recovery == nil {
		v, err = vault.Load(c.LocalVault, c.SecretFile)
		if err == nil {
			cipher, _ := vault.NormalizeEncryption(c.Encryption)
			if cipher != v.Encryption() {
				err = errors.New("the configured encryption does not match the repository")
			}
		}
	} else {
		kit := h.Recovery.RecoveryKit
		if !filepath.IsAbs(kit) {
			err = errors.New("choose the original recovery kit folder")
		} else {
			var fingerprint []byte
			fingerprint, err = os.ReadFile(filepath.Join(kit, "fingerprint.txt"))
			if err != nil {
				err = fmt.Errorf("read repository fingerprint from the recovery kit: %w", err)
			} else {
				v, err = vault.Recover(ctx, s, filepath.Join(kit, "private.json"), strings.TrimSpace(string(fingerprint)))
			}
		}
	}
	if err == nil {
		err = vault.Validate(ctx, s, v)
	}
	if err != nil {
		close()
		return nil, nil, c, nil, err
	}
	return s, v, c, close, nil
}

func (h DesktopHistory) Snapshots(ctx context.Context) ([]model.Snapshot, error) {
	s, v, _, close, err := h.open(ctx)
	if err != nil {
		return nil, err
	}
	defer close()
	points, err := engine.ListSnapshots(ctx, s, v)
	slices.Reverse(points)
	return points, err
}

type RestoreEntry struct {
	Path string
	Kind string
	Size int64
}

func (h DesktopHistory) Entries(ctx context.Context, id string) ([]RestoreEntry, error) {
	s, v, _, close, err := h.open(ctx)
	if err != nil {
		return nil, err
	}
	defer close()
	snapshot, err := engine.ReadSnapshot(ctx, s, v, id)
	if err != nil {
		return nil, err
	}
	entries := make([]RestoreEntry, 0, len(snapshot.Entries))
	for _, entry := range snapshot.Entries {
		entries = append(entries, RestoreEntry{Path: entry.Path, Kind: entry.Kind, Size: entry.Size})
	}
	return entries, nil
}

func ReadDesktopHealth(ctx context.Context, configPath string) (maint.VerificationStatus, error) {
	s, v, c, close, err := (DesktopHistory{ConfigPath: configPath}).open(ctx)
	if err != nil {
		return maint.VerificationStatus{}, err
	}
	defer close()
	return maint.ReadVerificationStatus(ctx, s, v, filepath.Join(c.CacheDir, v.Fingerprint()))
}

// TestDesktopPlanDestination authenticates the configured repository header.
func TestDesktopPlanDestination(ctx context.Context, configPath string) error {
	_, _, _, close, err := (DesktopHistory{ConfigPath: configPath}).open(ctx)
	if err != nil {
		return err
	}
	close()
	return nil
}

type recoveryReader struct{ store.Store }

func (recoveryReader) PutNew(context.Context, string, []byte) error { return os.ErrPermission }
func (recoveryReader) Delete(context.Context, string) error         { return os.ErrPermission }

// RestoreOffline recovers without local Sovrel state or writes to the original
// repository. The restore still verifies every object it reads.
func (h DesktopHistory) RestoreOffline(ctx context.Context, id, selection, destination string) error {
	if h.Recovery == nil || !filepath.IsAbs(destination) {
		return errors.New("choose a recovery kit and an absolute restore destination")
	}
	s, v, c, close, err := h.open(ctx)
	if err != nil {
		return err
	}
	defer close()
	if c.Repository.LocalPath != "" && desktopPathInside(destination, filepath.Join(c.Repository.LocalPath, filepath.FromSlash(c.Repository.Prefix))) {
		return errors.New("restore to a folder outside the backup repository")
	}
	reportOperation(ctx, OperationProgress{Phase: PhaseRestore})
	return maint.RestoreWithProgress(ctx, recoveryReader{s}, v, id, selection, destination, "", observeRestore(ctx, nil))
}
