package app

import (
	"context"
	"errors"
	"fmt"
	"io"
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

var (
	ErrDesktopRecoveryNotFound = errors.New("no Sovrel repository found at the backup location")
	ErrDesktopRecoveryKit      = errors.New("the recovery kit fingerprint could not be read")
)

// TestDesktopRecoverySource looks for a Sovrel recovery envelope without
// creating a repository or requiring the recovery kit.
func TestDesktopRecoverySource(ctx context.Context, request DesktopSetup) error {
	repository, err := request.destination(request.Prefix)
	if err != nil {
		return DesktopDestinationInputError{err}
	}
	s, closeStore, err := openDesktopStore(ctx, repository, true)
	if err == nil {
		defer closeStore()
		err = vault.CheckRecoveryHeader(ctx, s)
	}
	return desktopRecoverySourceError(err)
}

// DesktopPhraseRecoveryAvailable helps the wizard choose the appropriate
// first unlock method. A damaged optional phrase record does not prevent kit
// recovery; the caller can still present that method.
func DesktopPhraseRecoveryAvailable(ctx context.Context, request DesktopSetup) (bool, error) {
	repository, err := request.destination(request.Prefix)
	if err != nil {
		return false, DesktopDestinationInputError{err}
	}
	s, closeStore, err := openDesktopStore(ctx, repository, true)
	if err != nil {
		return false, desktopRecoverySourceError(err)
	}
	defer closeStore()
	return vault.PhraseRecoveryAvailable(ctx, s)
}

func desktopRecoverySourceError(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: %w", ErrDesktopRecoveryNotFound, err)
	}
	return err
}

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
	// UnlockedVault holds only derived repository keys for the current restore
	// session. The user's phrase is never retained in the recovery form state.
	UnlockedVault *vault.Vault
}

// OpenDesktopRecoverySession verifies the supplied phrase or kit once, then
// returns a read-only session that does not retain the phrase.
func OpenDesktopRecoverySession(ctx context.Context, request DesktopSetup) (DesktopHistory, []model.Snapshot, error) {
	h := DesktopHistory{Recovery: &request}
	s, v, _, closeStore, err := h.open(ctx)
	if err != nil {
		return DesktopHistory{}, nil, err
	}
	defer closeStore()
	points, err := engine.ListSnapshots(ctx, s, v)
	if err != nil {
		return DesktopHistory{}, nil, err
	}
	slices.Reverse(points)
	request.Phrase = ""
	return DesktopHistory{Recovery: &request, UnlockedVault: v}, points, nil
}

func openDesktopStore(ctx context.Context, repository store.Config, readOnly bool) (store.Store, func(), error) {
	open := store.OpenExisting
	if readOnly {
		open = store.OpenReadOnly
	}
	s, err := open(ctx, repository)
	if err != nil {
		return nil, nil, err
	}
	return s, func() {
		if closer, ok := s.(io.Closer); ok {
			_ = closer.Close()
		}
	}, nil
}

func (request DesktopSetup) recoverVault(ctx context.Context, s store.Store) (*vault.Vault, error) {
	if request.Phrase != "" {
		v, err := vault.RecoverWithPhrase(ctx, s, []byte(request.Phrase))
		return v, desktopRecoverySourceError(err)
	}
	key, fingerprint := request.RecoveryPrivateKey, request.RecoveryFingerprint
	if key == "" {
		if !filepath.IsAbs(request.RecoveryKit) {
			return nil, errors.New("choose the original recovery kit folder")
		}
		key = filepath.Join(request.RecoveryKit, "private.json")
		var err error
		fingerprint, err = vault.ReadRecoveryFingerprint(filepath.Join(request.RecoveryKit, "fingerprint.txt"))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrDesktopRecoveryKit, err)
		}
	} else if !filepath.IsAbs(key) {
		return nil, errors.New("choose an absolute recovery private key path")
	}
	v, err := vault.Recover(ctx, s, key, fingerprint)
	if errors.Is(err, vault.ErrRecoveryPrivateKey) {
		return nil, err
	}
	return v, desktopRecoverySourceError(err)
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
	s, closeStore, err := openDesktopStore(ctx, c.Repository, h.Recovery != nil)
	if err != nil {
		if h.Recovery != nil {
			err = desktopRecoverySourceError(err)
		}
		return nil, nil, c, nil, err
	}
	var v *vault.Vault
	if h.Recovery != nil {
		if h.UnlockedVault != nil {
			v = h.UnlockedVault
			err = vault.Validate(ctx, s, v)
		} else {
			v, err = h.Recovery.recoverVault(ctx, s)
		}
	} else {
		v, err = vault.Load(c.LocalVault, c.SecretFile)
		if err == nil {
			cipher, _ := vault.NormalizeEncryption(c.Encryption)
			if cipher != v.Encryption() {
				err = errors.New("the configured encryption does not match the repository")
			} else {
				err = vault.Validate(ctx, s, v)
			}
		}
	}
	if err != nil {
		closeStore()
		return nil, nil, c, nil, err
	}
	return s, v, c, closeStore, nil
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
	if c.Repository.LocalPath == "" {
		transfers := newTransferStore(s, c, nil, v, nil)
		defer transfers.close()
		s = transfers
	}
	return maint.RestoreWithProgress(ctx, s, v, id, selection, destination, "", observeRestore(ctx, nil))
}
