package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"runtime"
	"sort"
	"strings"
	"time"

	smb2 "github.com/hirochachacha/go-smb2/v2"
	"github.com/hirochachacha/go-smb2/v2/auth"
	"github.com/hirochachacha/go-smb2/v2/x/protocol"
	"github.com/hirochachacha/go-smb2/v2/x/wire"
	"sovrel.local/sovrel/internal/space"
)

type SMBConfig struct {
	Share    string `yaml:"share"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	Domain   string `yaml:"domain,omitempty"`
	Port     int    `yaml:"port,omitempty"`
}

const smbLockName = ".sovrel-smb-lock"

var (
	ErrSMBLogon         = errors.New("SMB sign-in failed")
	ErrSMBShareNotFound = errors.New("SMB share was not found on the server")
	ErrSMBWrite         = errors.New("SMB destination does not allow creating and removing backup data")
	ErrSMBHostNotFound  = errors.New("SMB server name could not be resolved")
)

// NTSTATUS codes returned by SMB servers.
const (
	smbNoSuchFile     = 0xc000000f
	smbLogonFailure   = 0xc000006d
	smbBadNetworkName = 0xc00000cc
)

type smbStore struct {
	session *smb2.Session
	share   *smb2.Share
	prefix  string
}

func smbHasStatus(err error, code uint32) bool {
	var status *protocol.ResponseError
	return errors.As(err, &status) && status.Code == code
}

// IsSMBConnectionError identifies failures for which a fresh SMB session can help.
func IsSMBConnectionError(err error) bool {
	var transport *protocol.TransportError
	var network *net.OpError
	var lookup *net.DNSError
	return errors.As(err, &transport) || errors.As(err, &network) || errors.As(err, &lookup)
}

func dialSMB(ctx context.Context, dial func(context.Context, string) (*smb2.Session, error), server string) (*smb2.Session, error) {
	for attempt := 0; ; attempt++ {
		session, err := dial(ctx, server)
		if !IsSMBConnectionError(err) || attempt == 2 || ctx.Err() != nil {
			return session, err
		}
		timer := time.NewTimer(time.Second << attempt)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func newSMB(ctx context.Context, c Config, create bool) (Store, error) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return nil, errors.New("integrated SMB repositories are supported on Windows and macOS")
	}
	if c.SMB == nil {
		return nil, errors.New("SMB configuration is required")
	}
	config, folder, err := c.SMB.Normalize()
	if err != nil {
		return nil, err
	}
	server, shareName, _ := strings.Cut(strings.TrimPrefix(config.Share, "//"), "/")
	credential := auth.NTLMCredential{User: config.Username, Password: config.Password}
	if config.Domain != "" {
		credential.Domain = &config.Domain
	}
	dialer := smb2.Dialer{Credentials: credential, RequireMessageSigning: true, SpecifiedDialects: []smb2.Dialect{smb2.SMB311}, TransportDialer: smb2.TCPDialer{Port: config.Port, Dialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}}}
	session, err := dialSMB(ctx, dialer.Dial, server)
	if err != nil {
		if smbHasStatus(err, smbLogonFailure) || errors.Is(err, os.ErrPermission) {
			return nil, fmt.Errorf("%w: %w", ErrSMBLogon, err)
		}
		var lookup *net.DNSError
		if errors.As(err, &lookup) {
			return nil, fmt.Errorf("%w: %w; check the network or use the NAS's fully qualified name or stable IP address", ErrSMBHostNotFound, err)
		}
		return nil, fmt.Errorf("connect to SMB share: %w", err)
	}
	share, err := session.Mount(ctx, shareName)
	if err != nil {
		session.Close()
		if smbHasStatus(err, smbBadNetworkName) {
			return nil, fmt.Errorf("%w: %w", ErrSMBShareNotFound, err)
		}
		return nil, fmt.Errorf("mount SMB share: %w", err)
	}
	prefix := strings.Trim(c.Prefix, "/")
	if folder != "" {
		prefix = path.Join(folder, prefix)
	}
	if prefix != "" && create {
		if err = share.MkdirAll(ctx, prefix, 0700); err != nil {
			share.Unmount(ctx)
			session.Close()
			return nil, err
		}
	}
	return &smbStore{session: session, share: share, prefix: prefix}, nil
}

func (s *smbStore) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(s.share.Unmount(ctx), s.session.Close())
}

func (s *smbStore) object(key string) string { return path.Join(s.prefix, key) }

func (s *smbStore) CheckSpace(ctx context.Context, need uint64) error {
	info, err := s.share.Statfs(ctx, strings.ReplaceAll(s.object("."), "/", "\\"))
	if err != nil {
		// Some appliances do not implement FileFsFullSizeInformation.
		if smbHasStatus(err, 0xc00000bb) || smbHasStatus(err, 0xc0000003) {
			return nil
		}
		return fmt.Errorf("query SMB free space: %w", err)
	}
	return space.Require("SMB share", space.Bytes(info.AvailableBlockCount(), info.BlockSize()), need)
}

func (s *smbStore) checkWrite(ctx context.Context) error {
	name, err := randomName()
	if err != nil {
		return err
	}
	file := strings.ReplaceAll(s.object(tempPrefix+name), "/", `\`)
	// Request deletion when opening the file so a read-only or upload-only
	// share cannot leave behind a probe. FILE_CREATE never opens an old file.
	opened, err := s.share.Request().Create(file, wire.FILE_WRITE_DATA|wire.DELETE|wire.SYNCHRONIZE,
		wire.FILE_CREATE, wire.FILE_NON_DIRECTORY_FILE|wire.FILE_DELETE_ON_CLOSE, wire.FILE_ATTRIBUTE_NORMAL).Do(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSMBWrite, err)
	}
	created, err := opened.Create(0)
	if err != nil {
		opened.Close()
		return fmt.Errorf("%w: %w", ErrSMBWrite, err)
	}
	id := created.FileId().Decode()
	opened.Close()
	response, writeErr := s.share.Request().WithFileID(id).Write([]byte{0}, 0).Do(ctx)
	if writeErr == nil {
		written, err := response.Write(0)
		writeErr = err
		if err == nil && written.Count() != 1 {
			writeErr = io.ErrShortWrite
		}
		response.Close()
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	closed, closeErr := s.share.Request().WithFileID(id).Close().Do(cleanup)
	if closeErr == nil {
		closed.Close()
	}
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("%w: %w", ErrSMBWrite, err)
	}
	return nil
}

// Some servers return STATUS_NO_SUCH_FILE for object lookups instead of
// STATUS_OBJECT_NAME_NOT_FOUND. Preserve the protocol error for diagnostics.
func smbObjectMissing(err error) bool {
	// A compound request can return one status per operation. Never treat a
	// mixed result (such as a signature error and a missing file) as absent.
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		switch e := cause.(type) {
		case interface{ Unwrap() []error }:
			parts := e.Unwrap()
			for _, part := range parts {
				if !smbObjectMissing(part) {
					return false
				}
			}
			return len(parts) > 0
		case *protocol.ResponseError:
			return e.Code == smbNoSuchFile || errors.Is(e, os.ErrNotExist)
		}
	}
	return errors.Is(err, os.ErrNotExist)
}

func smbObjectError(err error) error {
	if smbObjectMissing(err) && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %w", os.ErrNotExist, err)
	}
	return err
}

func (s *smbStore) Get(ctx context.Context, key string) ([]byte, error) {
	if err := validate(key); err != nil {
		return nil, err
	}
	f, err := s.share.Open(ctx, s.object(key))
	if err != nil {
		return nil, smbObjectError(err)
	}
	defer f.Close(context.WithoutCancel(ctx))
	info, err := f.Stat(ctx)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("non-regular object %s", key)
	}
	return readObject(f.WithContext(ctx), info.Size(), maxObjectSizeForKey(key))
}

func (s *smbStore) withLock(ctx context.Context, action func() error) error {
	lock, err := s.share.OpenFile(ctx, s.object(smbLockName), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer lock.Close(cleanup)
	rangeOne := smb2.ByteRange{Offset: 0, Length: 1}
	if err := lock.Lock(ctx, []smb2.LockRange{{Range: rangeOne, Exclusive: true}}, false); err != nil {
		return err
	}
	defer lock.Unlock(cleanup, []smb2.ByteRange{rangeOne})
	return action()
}

func (s *smbStore) stage(ctx context.Context, key string, data []byte) (string, error) {
	name, err := randomName()
	if err != nil {
		return "", err
	}
	temp := path.Join(path.Dir(key), tempPrefix+name)
	f, err := s.share.OpenFile(ctx, s.object(temp), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, writeErr := f.ReadFrom(ctx, bytes.NewReader(data))
	if writeErr == nil {
		writeErr = f.Sync(ctx)
	}
	closeErr := f.Close(context.WithoutCancel(ctx))
	if writeErr != nil {
		_ = s.share.Remove(context.WithoutCancel(ctx), s.object(temp))
		return "", writeErr
	}
	if closeErr != nil {
		_ = s.share.Remove(context.WithoutCancel(ctx), s.object(temp))
		return "", closeErr
	}
	return temp, nil
}

func (s *smbStore) PutNew(ctx context.Context, key string, data []byte) error {
	if err := validate(key); err != nil {
		return err
	}
	if err := s.share.MkdirAll(ctx, s.object(path.Dir(key)), 0700); err != nil {
		return err
	}
	temp, err := s.stage(ctx, key, data)
	if err != nil {
		return err
	}
	defer s.share.Remove(context.WithoutCancel(ctx), s.object(temp))
	return s.withLock(ctx, func() error {
		_, err := s.share.Lstat(ctx, s.object(key))
		if err == nil {
			return ErrExists
		}
		if !smbObjectMissing(err) {
			return err
		}
		return s.share.Rename(ctx, s.object(temp), s.object(key))
	})
}

func (s *smbStore) Replace(ctx context.Context, key string, old, next []byte) error {
	if err := validate(key); err != nil {
		return err
	}
	temp, err := s.stage(ctx, key, next)
	if err != nil {
		return err
	}
	defer s.share.Remove(context.WithoutCancel(ctx), s.object(temp))
	return s.withLock(ctx, func() error {
		actual, err := s.Get(ctx, key)
		if err != nil {
			return err
		}
		if !bytes.Equal(actual, old) {
			return ErrConflict
		}
		return s.share.Rename(ctx, s.object(temp), s.object(key))
	})
}

func (s *smbStore) Delete(ctx context.Context, key string) error {
	if err := validate(key); err != nil {
		return err
	}
	return s.withLock(ctx, func() error {
		err := s.share.Remove(ctx, s.object(key))
		if smbObjectMissing(err) {
			return nil
		}
		return err
	})
}

func (s *smbStore) List(ctx context.Context, prefix string) ([]string, error) {
	return listSMBKeys(ctx, prefix, func(ctx context.Context, dir string) ([]smbDirectoryEntry, error) {
		return smbDirectory(ctx, s.share, s.object(dir))
	})
}

func listSMBKeys(ctx context.Context, prefix string, readDir func(context.Context, string) ([]smbDirectoryEntry, error)) ([]string, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, err
	}
	var result []string
	var walk func(string) error
	walk = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := readDir(ctx, dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.name
			if temporaryName(name) || name == smbLockName {
				continue
			}
			key := path.Join(dir, name)
			if entry.directory {
				if strings.HasPrefix(prefix, key+"/") || strings.HasPrefix(key, prefix) {
					if entry.reparse {
						return fmt.Errorf("unexpected SMB reparse-point directory: %s", key)
					}
					if err := walk(key); err != nil {
						return err
					}
				}
				continue
			}
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			if !entry.regular {
				return fmt.Errorf("unexpected non-file SMB object: %s", key)
			}
			if err := validate(key); err != nil {
				return err
			}
			result = append(result, key)
		}
		return nil
	}
	if err := walk("."); err != nil {
		return nil, err
	}
	sort.Strings(result)
	return result, nil
}

type smbDirectoryEntry struct {
	name                        string
	directory, regular, reparse bool
}

// Some Samba versions return an invalid ShortNameLength in
// FILE_ID_BOTH_DIR_INFORMATION. Query the simpler directory information class
// and validate every record before using its name or attributes.
func smbDirectory(ctx context.Context, share *smb2.Share, dir string) ([]smbDirectoryEntry, error) {
	// Raw SMB requests bypass Share's path normalization. Windows SMB servers
	// reject slash-separated nested names even though Samba accepts them.
	smbPath := strings.ReplaceAll(dir, "/", `\`)
	if smbPath == "." {
		smbPath = "" // SMB CREATE uses an empty filename to open the share root.
	}
	opened, err := share.Request().WithFollowSymlinks(false).
		Create(smbPath, wire.FILE_LIST_DIRECTORY|wire.FILE_READ_ATTRIBUTES|wire.READ_CONTROL|wire.SYNCHRONIZE,
			wire.FILE_OPEN, wire.FILE_DIRECTORY_FILE|wire.FILE_OPEN_REPARSE_POINT, wire.FILE_ATTRIBUTE_NORMAL).Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("open SMB directory %q: %w", dir, err)
	}
	created, err := opened.Create(0)
	if err != nil {
		opened.Close()
		return nil, err
	}
	id := created.FileId().Decode()
	opened.Close()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if response, err := share.Request().WithFileID(id).Close().Do(cleanup); err == nil {
			response.Close()
		}
	}()
	var result []smbDirectoryEntry
	for {
		response, err := share.Request().WithFileID(id).QueryDir(wire.FileDirectoryInformation, "*", 64<<10).Do(ctx)
		if err != nil {
			var status *protocol.ResponseError
			if errors.As(err, &status) && (status.Code == 0x80000006 || status.Code == smbNoSuchFile) {
				return result, nil
			}
			return nil, fmt.Errorf("query SMB directory %q: %w", dir, err)
		}
		query, err := response.QueryDir(0)
		if err != nil {
			response.Close()
			return nil, err
		}
		payload := query.Output()
		if len(payload) == 0 {
			response.Close()
			return result, nil
		}
		for len(payload) > 0 {
			entry := wire.FileDirectoryInformationDecoder(payload)
			if entry.IsInvalid() {
				response.Close()
				return nil, errors.New("invalid SMB directory entry")
			}
			name := entry.FileName()
			if name != "." && name != ".." {
				attributes := entry.FileAttributes()
				result = append(result, smbDirectoryEntry{
					name: name, directory: attributes&wire.FILE_ATTRIBUTE_DIRECTORY != 0,
					regular: attributes&(wire.FILE_ATTRIBUTE_DIRECTORY|wire.FILE_ATTRIBUTE_REPARSE_POINT) == 0,
					reparse: attributes&wire.FILE_ATTRIBUTE_REPARSE_POINT != 0,
				})
			}
			next := entry.NextEntryOffset()
			if next == 0 {
				break
			}
			payload = payload[next:]
		}
		response.Close()
	}
}

var _ CASStore = (*smbStore)(nil)
var _ io.Closer = (*smbStore)(nil)
