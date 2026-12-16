// Package store contains the immutable-object repository backends.
package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"sovrel.local/sovrel/internal/durable"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/space"
)

var (
	ErrExists   = fs.ErrExist
	ErrNotFound = fs.ErrNotExist
	ErrConflict = errors.New("object changed")
)

type Config struct {
	Remote          *RemoteConfig `yaml:"remote,omitempty"`
	ObjectLockDays  int           `yaml:"object_lock_days,omitempty"`
	ObjectLockMode  string        `yaml:"object_lock_mode,omitempty"`
	Endpoint        string        `yaml:"endpoint"`
	Region          string        `yaml:"region"`
	Bucket          string        `yaml:"bucket"`
	Prefix          string        `yaml:"prefix"`
	LocalPath       string        `yaml:"local_path"`
	PathStyle       bool          `yaml:"path_style"`
	AccessKeyID     string        `yaml:"access_key_id"`
	SecretAccessKey string        `yaml:"secret_access_key"`
	SessionToken    string        `yaml:"session_token"`
	SMB             *SMBConfig    `yaml:"smb,omitempty"`
}

type Store interface {
	Get(context.Context, string) ([]byte, error)
	PutNew(context.Context, string, []byte) error
	List(context.Context, string) ([]string, error)
	Delete(context.Context, string) error
}

// CASStore additionally supports atomic compare-and-swap on existing records.
type CASStore interface {
	Store
	Replace(context.Context, string, []byte, []byte) error
}

func New(ctx context.Context, c Config) (Store, error) {
	return open(ctx, c, createRepository)
}

// OpenExisting opens a destination without creating a local or SMB directory.
func OpenExisting(ctx context.Context, c Config) (Store, error) {
	return open(ctx, c, existingRepository)
}

// OpenReadOnly opens a recovery source without requiring the directory ACLs
// used to keep writable repositories private. Objects are still authenticated
// by the recovery caller, and the returned store does not accept writes.
func OpenReadOnly(ctx context.Context, c Config) (Store, error) {
	s, err := open(ctx, c, readOnlyRepository)
	if err != nil {
		return nil, err
	}
	return readOnlyStore{s}, nil
}

// IsReadOnly identifies intentionally read-only recovery sessions. Actual
// access failures on writable repositories must still be reported.
func IsReadOnly(s Store) bool {
	r, ok := s.(interface{ ReadOnly() bool })
	return ok && r.ReadOnly()
}

type readOnlyStore struct{ Store }

func (readOnlyStore) ReadOnly() bool { return true }

func (readOnlyStore) PutNew(context.Context, string, []byte) error { return os.ErrPermission }
func (readOnlyStore) Delete(context.Context, string) error         { return os.ErrPermission }
func (s readOnlyStore) Close() error {
	if closer, ok := s.Store.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

// CheckAccess verifies directory access or remote authentication without
// provisioning a repository or walking its object history.
func CheckAccess(ctx context.Context, c Config) error {
	return checkAccess(ctx, c, false)
}

// CheckBackupAccess also checks that an SMB destination accepts writes.
func CheckBackupAccess(ctx context.Context, c Config) error {
	return checkAccess(ctx, c, true)
}

func checkAccess(ctx context.Context, c Config, checkSMBWrites bool) error {
	if c.Remote != nil {
		r, err := openRemote(c)
		if err != nil {
			return err
		}
		target := "sovrel:"
		if c.Remote.Provider == "b2" {
			target += strings.SplitN(c.Prefix, "/", 2)[0]
		}
		_, err = r.run(ctx, 16<<20, "lsf", target, "--max-depth", "1", "--dirs-only")
		return err
	}
	if c.LocalPath != "" {
		if !filepath.IsAbs(c.LocalPath) {
			return errors.New("choose an absolute destination folder")
		}
		prefix := strings.TrimSuffix(c.Prefix, "/")
		if c.Prefix != "" && !validKey(prefix) {
			return errors.New("invalid repository prefix")
		}
		root, err := os.OpenRoot(c.LocalPath)
		if err != nil {
			return err
		}
		defer root.Close()
		if prefix == "" {
			prefix = "."
		}
		dir, err := root.Open(filepath.FromSlash(prefix))
		if err != nil {
			return err
		}
		defer dir.Close()
		_, err = dir.Readdirnames(1)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		return ctx.Err()
	}
	s, err := OpenExisting(ctx, c)
	if err != nil {
		return err
	}
	switch backend := s.(type) {
	case *s3Store:
		return backend.checkAccess(ctx)
	case *smbStore:
		defer backend.Close()
		if _, err := smbDirectory(ctx, backend.share, backend.object(".")); err != nil {
			return err
		}
		if checkSMBWrites {
			return backend.checkWrite(ctx)
		}
		return nil
	default:
		return errors.New("unsupported destination")
	}
}

type repositoryOpenMode uint8

const (
	existingRepository repositoryOpenMode = iota
	createRepository
	readOnlyRepository
)

func open(ctx context.Context, c Config, mode repositoryOpenMode) (Store, error) {
	if c.Remote != nil {
		return openRemote(c)
	}
	create := mode == createRepository
	if c.Prefix != "" && !validKey(strings.TrimSuffix(c.Prefix, "/")) {
		return nil, errors.New("invalid repository prefix")
	}
	if c.SMB != nil {
		if c.Bucket != "" || c.Endpoint != "" || c.LocalPath != "" || c.AccessKeyID != "" || c.SecretAccessKey != "" || c.SessionToken != "" {
			return nil, errors.New("choose exactly one repository backend")
		}
		return newSMB(ctx, c, create)
	}
	if (c.AccessKeyID == "") != (c.SecretAccessKey == "") || (c.SessionToken != "" && c.AccessKeyID == "") {
		return nil, errors.New("repository access_key_id and secret_access_key must be set together; session_token requires both")
	}
	if c.LocalPath != "" {
		if c.Bucket != "" || c.Endpoint != "" || c.AccessKeyID != "" {
			return nil, errors.New("choose either local_path or an S3 bucket")
		}
		if !filepath.IsAbs(c.LocalPath) {
			return nil, errors.New("local_path must be absolute")
		}
		if mode != readOnlyRepository {
			if err := privatefile.CheckRootPathForWrite(c.LocalPath); err != nil {
				return nil, err
			}
		}
		_, existingErr := os.Lstat(c.LocalPath)
		if existingErr != nil && !errors.Is(existingErr, os.ErrNotExist) {
			return nil, existingErr
		}
		if errors.Is(existingErr, os.ErrNotExist) {
			if !create {
				return nil, existingErr
			}
			if err := os.MkdirAll(c.LocalPath, 0700); err != nil {
				return nil, err
			}
			created, err := os.Open(c.LocalPath)
			if err != nil {
				return nil, err
			}
			if err := privatefile.RestrictRepositoryOpen(created); err != nil {
				created.Close()
				return nil, err
			}
			if err := created.Close(); err != nil {
				return nil, err
			}
		}
		root, err := os.OpenRoot(c.LocalPath)
		if err != nil {
			return nil, err
		}
		checkPath := c.LocalPath
		if c.Prefix != "" {
			prefix := strings.TrimSuffix(c.Prefix, "/")
			checkPath = filepath.Join(c.LocalPath, filepath.FromSlash(prefix))
			if mode != readOnlyRepository {
				if err := privatefile.CheckRootPathForWrite(checkPath); err != nil {
					root.Close()
					return nil, err
				}
			}
			_, prefixErr := os.Lstat(checkPath)
			if prefixErr != nil && !errors.Is(prefixErr, os.ErrNotExist) {
				root.Close()
				return nil, prefixErr
			}
			if errors.Is(prefixErr, os.ErrNotExist) {
				if !create {
					root.Close()
					return nil, prefixErr
				}
				if err = root.MkdirAll(prefix, 0700); err != nil {
					root.Close()
					return nil, err
				}
				created, openErr := root.Open(prefix)
				if openErr != nil {
					root.Close()
					return nil, openErr
				}
				if err = privatefile.RestrictRepositoryOpen(created); err != nil {
					created.Close()
					root.Close()
					return nil, err
				}
				if err = created.Close(); err != nil {
					root.Close()
					return nil, err
				}
			}
			sub, err := root.OpenRoot(prefix)
			root.Close()
			if err != nil {
				return nil, err
			}
			root = sub
		}
		if mode != readOnlyRepository {
			dir, err := root.Stat(".")
			if err == nil {
				err = privatefile.CheckDirectory(checkPath, dir)
			}
			if err != nil {
				root.Close()
				return nil, fmt.Errorf("open private repository directory %q: %w", checkPath, err)
			}
		}
		return &localStore{root}, nil
	}
	return newS3(ctx, c)
}

func validKey(key string) bool {
	if !fs.ValidPath(key) || key == "." || strings.ContainsAny(key, "\\\x00") {
		return false
	}
	for part := range strings.SplitSeq(key, "/") {
		if temporaryName(part) {
			return false
		}
	}
	return true
}

const tempPrefix = ".sovrel-tmp-"

// Ignore temporary files left by interrupted version 1 local writes.
const v1TempPrefix = "\x2e\x72\x75\x73\x74\x69\x63-tmp-"

func temporaryName(name string) bool {
	return name == ".sovrel-local-lock" || name == smbLockName || strings.HasPrefix(name, tempPrefix) || strings.HasPrefix(name, v1TempPrefix)
}

func validate(key string) error {
	if !validKey(key) {
		return fmt.Errorf("invalid repository object key %q", key)
	}
	return nil
}
func validatePrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	return validate(strings.TrimSuffix(prefix, "/"))
}

// The largest v1 object is a 512 MiB snapshot manifest plus its envelopes.
// Bound reads even when the service omits or misstates the content length.
const maxObjectSize = 513 << 20

// Repository objects have very different format limits. Bound the ciphertext
// before allocating it, since an untrusted destination can replace an index
// or pack with a large unauthenticated object. Legacy manifests still need
// the full version-one limit.
func maxObjectSizeForKey(key string) int64 {
	switch {
	case strings.HasPrefix(key, "indexes/"):
		return 3 << 20 // at most 2 MiB of framed index plus its envelope
	case strings.HasPrefix(key, "packs/"):
		return 16 << 20 // at most 10 MiB of chunk payload and per-chunk headers
	case strings.HasPrefix(key, "snapshots/"):
		return maxObjectSize
	case strings.HasPrefix(key, "commits/"), strings.HasPrefix(key, "retiring/"),
		strings.HasPrefix(key, "expired/"), strings.HasPrefix(key, "health/missing-commits/"),
		key == "replica/ready-v1":
		return 1 << 10
	case key == "repo/recovery-v1", key == "repo/phrase-recovery-v1":
		return 64 << 10
	case key == "control/lock-v1", key == "health/integrity-failure":
		return 1 << 20
	default:
		return maxObjectSize // preserve the generic Store API for other keys
	}
}

func readObject(r io.Reader, size, limit int64) ([]byte, error) {
	if size > limit {
		return nil, errors.New("repository object exceeds size limit")
	}
	// Grow once for common pack sizes. Keep untrusted length hints bounded
	// and still read to EOF to detect trailing bytes.
	var out bytes.Buffer
	if size > 0 {
		out.Grow(int(min(size+bytes.MinRead, 12<<20)))
	}
	_, err := io.Copy(&out, io.LimitReader(r, limit+1))
	b := out.Bytes()
	if err == nil && size > int64(len(b)) {
		return nil, io.ErrUnexpectedEOF
	}
	if int64(len(b)) > limit {
		return nil, errors.New("repository object exceeds size limit")
	}
	return b, err
}

type localStore struct{ root *os.Root }

func (l *localStore) Close() error { return l.root.Close() }
func (l *localStore) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validate(key); err != nil {
		return nil, err
	}
	f, err := l.root.Open(key)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("non-regular object %s", key)
	}
	return readObject(f, info.Size(), maxObjectSizeForKey(key))
}
func (l *localStore) CheckSpace(_ context.Context, need uint64) error {
	return space.Check(l.root.Name(), need)
}

func (l *localStore) PutNew(ctx context.Context, key string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(key); err != nil {
		return err
	}
	if len(data) >= 1<<20 {
		if err := l.CheckSpace(ctx, uint64(len(data))); err != nil {
			return err
		}
	}
	dir := path.Dir(key)
	if err := l.root.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Link publishes the completed temporary file atomically and never replaces
	// an existing object, even when two backup processes race.
	return l.publish(ctx, key, data, false)
}

func (l *localStore) publish(ctx context.Context, key string, data []byte, replace bool) error {
	dir := path.Dir(key)
	name, err := randomName()
	if err != nil {
		return err
	}
	temp := path.Join(dir, tempPrefix+name)
	f, err := l.root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer l.root.Remove(temp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if replace {
		err = l.replaceFile(ctx, temp, key)
	} else {
		err = l.root.Link(temp, key)
	}
	if err != nil {
		return err
	}
	d, err := l.root.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return durable.SyncDirectory(d)
}
func (l *localStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, err
	}
	var out []string
	err := fs.WalkDir(l.root.FS(), ".", func(key string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if key == "." {
			return nil
		}
		if d.IsDir() {
			if !strings.HasPrefix(prefix, key+"/") && !strings.HasPrefix(key, prefix) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(key, prefix) || temporaryName(d.Name()) {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected non-file object: %s", key)
		}
		if err = validate(key); err != nil {
			return err
		}
		out = append(out, key)
		return nil
	})
	sort.Strings(out)
	return out, err
}
func (l *localStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(key); err != nil {
		return err
	}
	d, err := l.lockDir(ctx, path.Dir(key))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer d.Close()
	err = l.root.Remove(key)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (l *localStore) Replace(ctx context.Context, key string, old, next []byte) error {
	if err := validate(key); err != nil {
		return err
	}
	d, err := l.lockDir(ctx, path.Dir(key))
	if err != nil {
		return err
	}
	defer d.Close()
	actual, err := l.Get(ctx, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(actual, old) {
		return ErrConflict
	}
	return l.publish(ctx, key, next, true)
}
