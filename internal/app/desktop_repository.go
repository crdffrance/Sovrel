package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func (request DesktopSetup) destination(prefix string) (store.Config, error) {
	c := store.Config{Prefix: strings.TrimSpace(prefix)}
	switch request.RepositoryType {
	case "sftp", "webdav", "drive", "onedrive", "b2":
		c.Remote = &store.RemoteConfig{Provider: request.RepositoryType, ConfigFile: request.RemoteProfile, CAFile: request.RemoteCA}
		return c, store.ValidateRemote(c)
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

// Resolve the nearest existing ancestor too. A new destination can sit
// below an alias (/var and /private/var on macOS, for example).
func desktopCanonicalPath(p string) string {
	original := filepath.Clean(p)
	current := original
	for {
		if real, e := filepath.EvalSymlinks(current); e == nil {
			suffix, e := filepath.Rel(current, original)
			if e == nil && filepath.IsLocal(suffix) {
				return filepath.Join(real, suffix)
			}
			return original
		}
		parent := filepath.Dir(current)
		if parent == current {
			return original
		}
		current = parent
	}
}
func desktopPathInside(path, parent string) bool {
	path, parent = desktopCanonicalPath(path), desktopCanonicalPath(parent)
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
	id, err := DesktopPhraseRecoveryID(ctx, request)
	return id != "", err
}

func DesktopPhraseRecoveryID(ctx context.Context, request DesktopSetup) (string, error) {
	repository, err := request.destination(request.Prefix)
	if err != nil {
		return "", DesktopDestinationInputError{err}
	}
	s, closeStore, err := openDesktopStore(ctx, repository, true)
	if err != nil {
		return "", desktopRecoverySourceError(err)
	}
	defer closeStore()
	return vault.PhraseRecoveryID(ctx, s)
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
	index       *browseIndex
	readOnly    bool
	FromReplica bool
	ConfigPath  string
	Recovery    *DesktopSetup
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
	if h.FromReplica {
		if c.Replica == nil || h.Recovery != nil {
			return nil, nil, c, nil, errors.New("no second copy is configured")
		}
		primary := c.Repository
		c.Repository = *c.Replica
		c.Replica = &primary
		c.CacheDir = filepath.Join(c.CacheDir, "read-replica")
	}
	s, closeStore, err := openDesktopStore(ctx, c.Repository, h.Recovery != nil || h.FromReplica || h.readOnly)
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

type RestoreSearchResult struct {
	Plan     string
	Snapshot model.Snapshot
	Path     string
	Size     int64
}

// SearchRestoreFiles reads authenticated manifests once per point while
// keeping the result set bounded for a desktop search dialog.
func (h DesktopHistory) SearchRestoreFiles(ctx context.Context, query string, limit int) ([]RestoreSearchResult, error) {
	query = RestoreSearchText(strings.TrimSpace(query))
	if query == "" {
		return nil, errors.New("enter a file name to search")
	}
	return h.searchFiltered(ctx, limit, nil, query, func(name string) bool {
		return strings.Contains(RestoreSearchText(name), query)
	})
}

// RestoreSearchText produces a comparison key for text filters only. Keep the
// stored path unchanged for selecting and restoring the matching file.
func RestoreSearchText(name string) string {
	return strings.ToLower(norm.NFC.String(name))
}

// The tree already supplies a stored path. Keep byte-exact selection even
// on filesystems that can hold both Unicode spellings side by side.
func (h DesktopHistory) FileVersions(ctx context.Context, point model.Snapshot, path string) ([]RestoreSearchResult, error) {
	if path == "" {
		return nil, errors.New("enter a file name to search")
	}
	return h.searchFiltered(ctx, 250, &point, RestoreSearchText(path), func(name string) bool { return name == path })
}

func (h DesktopHistory) searchFiles(ctx context.Context, limit int, scope *model.Snapshot, match func(string) bool) ([]RestoreSearchResult, error) {
	return h.searchFiltered(ctx, limit, scope, "", match)
}
func (h DesktopHistory) searchFiltered(ctx context.Context, limit int, scope *model.Snapshot, key string, match func(string) bool) ([]RestoreSearchResult, error) {
	if limit <= 0 || limit > 500 {
		limit = 250
	}
	s, v, _, close, err := h.open(ctx)
	if err != nil {
		return nil, err
	}
	defer close()
	points, err := engine.ListSnapshots(ctx, s, v)
	if err != nil {
		return nil, err
	}
	result := make([]RestoreSearchResult, 0, min(limit, 32))
	limitReached := errors.New("search result limit reached")
	for i := len(points) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if scope != nil && (points[i].Host != scope.Host || points[i].Job != scope.Job) {
			continue
		}
		err := h.browse(ctx, s, v, points[i].ID, 0, key, func(entries []model.Entry, _ int, _ bool) error {
			for _, entry := range entries {
				if (entry.Kind != "file" && entry.Kind != "hardlink") || !match(entry.Path) {
					continue
				}
				result = append(result, RestoreSearchResult{Snapshot: points[i], Path: entry.Path, Size: entry.Size})
				if len(result) == limit {
					return limitReached
				}
			}
			return ctx.Err()
		})
		if err == limitReached {
			return result, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (h DesktopHistory) Entries(ctx context.Context, id string) ([]RestoreEntry, error) {
	s, v, _, close, err := h.open(ctx)
	if err != nil {
		return nil, err
	}
	defer close()
	var entries []RestoreEntry
	err = engine.VisitSnapshotEntries(ctx, s, v, id, func(page []model.Entry) error {
		for _, entry := range page {
			entries = append(entries, RestoreEntry{Path: entry.Path, Kind: entry.Kind, Size: entry.Size})
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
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

type DesktopDestinationCredentials struct {
	Kind     string
	Username string
	Domain   string
	Password string
}

func ReadDesktopDestinationCredentials(configPath string) (DesktopDestinationCredentials, error) {
	c, err := readConfig(configPath)
	if err != nil {
		return DesktopDestinationCredentials{}, err
	}
	if c.Repository.SMB != nil {
		return DesktopDestinationCredentials{Kind: "smb", Username: c.Repository.SMB.Username, Domain: c.Repository.SMB.Domain}, nil
	}
	if c.Repository.Bucket != "" {
		return DesktopDestinationCredentials{Kind: "s3", Username: c.Repository.AccessKeyID}, nil
	}
	return DesktopDestinationCredentials{}, errors.New("this destination has no account to reconnect")
}

// ReconnectDesktopDestination changes credentials only after proving access to
// the original repository with the local vault. Its location is never edited.
func ReconnectDesktopDestination(ctx context.Context, configPath string, credentials DesktopDestinationCredentials) error {
	c, err := readConfig(configPath)
	if err != nil {
		return err
	}
	if credentials.Username == "" || credentials.Password == "" {
		return errors.New("enter the account name and new secret")
	}
	repository := c.Repository
	switch {
	case repository.SMB != nil && credentials.Kind == "smb":
		smb := *repository.SMB
		smb.Username, smb.Password, smb.Domain = credentials.Username, credentials.Password, credentials.Domain
		repository.SMB = &smb
	case repository.Bucket != "" && credentials.Kind == "s3":
		repository.AccessKeyID, repository.SecretAccessKey = credentials.Username, credentials.Password
		repository.SessionToken = ""
	default:
		return errors.New("destination type changed; reconnect the existing plan instead")
	}
	if err := store.CheckBackupAccess(ctx, repository); err != nil {
		return err
	}
	s, closeStore, err := openDesktopStore(ctx, repository, false)
	if err != nil {
		return err
	}
	defer closeStore()
	v, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return err
	}
	if err := vault.Validate(ctx, s, v); err != nil {
		return fmt.Errorf("destination does not contain this plan's repository: %w", err)
	}
	return editConfigYAML(configPath, func(root *yaml.Node) error {
		repositoryNode := yamlField(root, "repository")
		if repositoryNode == nil || repositoryNode.Kind != yaml.MappingNode {
			return errors.New("repository settings are missing")
		}
		var current store.Config
		if err := repositoryNode.Decode(&current); err != nil {
			return err
		}
		if !reflect.DeepEqual(current, c.Repository) {
			return errors.New("destination settings changed during reconnect; retry")
		}
		if credentials.Kind == "smb" {
			smb := yamlField(repositoryNode, "smb")
			if smb == nil || smb.Kind != yaml.MappingNode {
				return errors.New("SMB settings are missing")
			}
			setConfigScalar(smb, "username", credentials.Username)
			setConfigScalar(smb, "password", credentials.Password)
			setConfigScalar(smb, "domain", credentials.Domain)
		} else {
			setConfigScalar(repositoryNode, "access_key_id", credentials.Username)
			setConfigScalar(repositoryNode, "secret_access_key", credentials.Password)
			removeConfigField(repositoryNode, "session_token")
		}
		return nil
	})
}

// RestoreOffline recovers without local Sovrel state or writes to the original
// repository. The restore still verifies every object it reads.
func (h DesktopHistory) RestoreOffline(ctx context.Context, id, selection, destination string) error {
	if selection == "" {
		return h.restoreOffline(ctx, id, nil, destination)
	}
	return h.restoreOffline(ctx, id, []string{selection}, destination)
}

func (h DesktopHistory) RestoreOfflinePaths(ctx context.Context, id string, paths []string, destination string) error {
	if len(paths) == 0 {
		return errors.New("select at least one path")
	}
	return h.restoreOffline(ctx, id, paths, destination)
}

func (h DesktopHistory) restoreOffline(ctx context.Context, id string, paths []string, destination string) error {
	return h.restoreOfflineWithLog(ctx, id, paths, destination, nil)
}

func (h DesktopHistory) restoreOfflineWithLog(ctx context.Context, id string, paths []string, destination string, journal *runLog) (err error) {
	if h.Recovery == nil && !h.FromReplica || !filepath.IsAbs(destination) {
		return errors.New("choose a recovery kit and an absolute restore destination")
	}
	ctx, finish := maint.WithRestoreWriteback(ctx)
	defer func() { finish(err == nil) }()
	s, v, c, close, err := h.open(ctx)
	if err != nil {
		return err
	}
	defer close()
	if h.FromReplica && c.Replica.LocalPath != "" && desktopPathInside(destination, filepath.Join(c.Replica.LocalPath, filepath.FromSlash(c.Replica.Prefix))) {
		return errors.New("restore to a folder outside the primary repository")
	}
	if c.Repository.LocalPath != "" && desktopPathInside(destination, filepath.Join(c.Repository.LocalPath, filepath.FromSlash(c.Repository.Prefix))) {
		return errors.New("restore to a folder outside the backup repository")
	}
	reportOperation(ctx, OperationProgress{Phase: PhaseRestore})
	if c.Repository.LocalPath == "" {
		transfers := newTransferStore(s, c, nil, v, nil)
		defer transfers.close()
		s = transfers
	}
	return maint.RestorePathsWithProgress(ctx, s, v, id, paths, destination, "", observeRestore(ctx, journal))
}

// RestoreCursor addresses a display window in one immutable restore point.
// A legacy single-manifest repository can also be sliced by row.
type RestoreCursor struct{ Page, Row int }
type RestoreWindow struct {
	Entries []RestoreEntry
	Next    RestoreCursor
	More    bool
}

const restoreWindowSize = 4096

var errWindowFull = errors.New("browse window full")

func (w *RestoreWindow) take(ctx context.Context, page []model.Entry, index, offset int, last bool, needle string) error {
	if offset < 0 || offset > len(page) {
		return errors.New("invalid restore cursor")
	}
	for j := offset; j < len(page); j++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := page[j]
		if needle != "" && !strings.Contains(RestoreSearchText(e.Path), needle) {
			continue
		}
		w.Entries = append(w.Entries, RestoreEntry{Path: e.Path, Kind: e.Kind, Size: e.Size})
		if len(w.Entries) == restoreWindowSize {
			w.Next = RestoreCursor{index, j + 1}
			if j+1 == len(page) {
				w.Next = RestoreCursor{index + 1, 0}
			}
			w.More = !last || j+1 < len(page)
			return errWindowFull
		}
	}
	return nil
}
func (h DesktopHistory) BrowseWindow(ctx context.Context, id, filter string, start RestoreCursor) (RestoreWindow, error) {
	var w RestoreWindow
	s, v, _, close, err := h.open(ctx)
	if err != nil {
		return w, err
	}
	defer close()
	needle := RestoreSearchText(strings.TrimSpace(filter))
	err = h.browse(ctx, s, v, id, start.Page, needle, func(page []model.Entry, index int, last bool) error {
		offset := 0
		if index == start.Page {
			offset = start.Row
		}
		return w.take(ctx, page, index, offset, last, needle)
	})
	if err != nil && !errors.Is(err, errWindowFull) {
		return RestoreWindow{}, err
	}
	return w, ctx.Err()
}
