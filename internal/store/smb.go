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
)

type SMBConfig struct {
	Share    string `yaml:"share"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	Domain   string `yaml:"domain,omitempty"`
	Port     int    `yaml:"port,omitempty"`
}

const smbLockName = ".sovrel-smb-lock"

type smbStore struct {
	session *smb2.Session
	share   *smb2.Share
	prefix  string
}

func parseSMBShare(raw string) (string, string, error) {
	share := strings.ReplaceAll(raw, `\`, "/")
	share = strings.TrimPrefix(share, "//")
	parts := strings.Split(share, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.ContainsAny(parts[0], ":@?#") || strings.ContainsAny(parts[1], ":@?#") {
		return "", "", errors.New("SMB share must be //server/share")
	}
	return parts[0], parts[1], nil
}

func newSMB(ctx context.Context, c Config, create bool) (Store, error) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return nil, errors.New("integrated SMB repositories are supported on Windows and macOS")
	}
	if c.SMB == nil || c.SMB.Username == "" || c.SMB.Password == "" {
		return nil, errors.New("SMB username and password are required")
	}
	server, shareName, err := parseSMBShare(c.SMB.Share)
	if err != nil {
		return nil, err
	}
	if c.SMB.Port < 0 || c.SMB.Port > 65535 {
		return nil, errors.New("SMB port must be between 1 and 65535")
	}
	credential := auth.NTLMCredential{User: c.SMB.Username, Password: c.SMB.Password}
	if c.SMB.Domain != "" {
		credential.Domain = &c.SMB.Domain
	}
	dialer := smb2.Dialer{Credentials: credential, RequireMessageSigning: true, SpecifiedDialects: []smb2.Dialect{smb2.SMB311}, TransportDialer: smb2.TCPDialer{Port: c.SMB.Port, Dialer: &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}}}
	session, err := dialer.Dial(ctx, server)
	if err != nil {
		return nil, fmt.Errorf("connect to SMB share: %w", err)
	}
	share, err := session.Mount(ctx, shareName)
	if err != nil {
		session.Close()
		return nil, fmt.Errorf("mount SMB share: %w", err)
	}
	prefix := strings.Trim(c.Prefix, "/")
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

func (s *smbStore) Get(ctx context.Context, key string) ([]byte, error) {
	if err := validate(key); err != nil {
		return nil, err
	}
	f, err := s.share.Open(ctx, s.object(key))
	if err != nil {
		return nil, err
	}
	defer f.Close(context.WithoutCancel(ctx))
	info, err := f.Stat(ctx)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("non-regular object %s", key)
	}
	return readObject(f.WithContext(ctx), info.Size())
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
		if !errors.Is(err, os.ErrNotExist) {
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
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	})
}

func (s *smbStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := validatePrefix(prefix); err != nil {
		return nil, err
	}
	var result []string
	var walk func(string) error
	walk = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := smbDirectory(ctx, s.share, s.object(dir))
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
	name               string
	directory, regular bool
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
	opened, err := share.Request().WithFollowSymlinks(true).
		Create(smbPath, wire.FILE_LIST_DIRECTORY|wire.FILE_READ_ATTRIBUTES|wire.READ_CONTROL|wire.SYNCHRONIZE,
			wire.FILE_OPEN, wire.FILE_DIRECTORY_FILE, wire.FILE_ATTRIBUTE_NORMAL).Do(ctx)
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
			if errors.As(err, &status) && (status.Code == 0x80000006 || status.Code == 0xC000000F) {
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
				result = append(result, smbDirectoryEntry{name: name, directory: attributes&wire.FILE_ATTRIBUTE_DIRECTORY != 0, regular: attributes&(wire.FILE_ATTRIBUTE_DIRECTORY|wire.FILE_ATTRIBUTE_REPARSE_POINT) == 0})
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
