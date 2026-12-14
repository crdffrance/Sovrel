package vault

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"sovrel.local/sovrel/internal/durable"
	"sovrel.local/sovrel/internal/privatefile"
)

// writeNew fsyncs before publishing and never replaces an existing path.
func writeNew(name string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(name)
	if err := privatefile.CheckRootPathForWrite(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil {
		return err
	} else if err := privatefile.CheckKeyDirectory(dir, info); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sovrel-key-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	staged, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		return err
	}
	if err = privatefile.RestrictOpen(tmp, mode); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	current, err := os.Lstat(tmp.Name())
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(staged, current) {
		return errors.New("recovery key staging file changed before publication")
	}
	if err = os.Link(tmp.Name(), name); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return durable.SyncDirectory(d)
}

// replacePrivate atomically replaces a private regular file, retaining its owner
// and permissions. A directory sync makes the rename durable across a restart.
func replacePrivate(name string, data []byte) error {
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(name)); err != nil {
		return err
	}
	old, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !old.Mode().IsRegular() {
		return fmt.Errorf("expected a private regular file: %s", name)
	}
	if err := privatefile.Check(name, old); err != nil {
		return err
	}
	dir := filepath.Dir(name)
	tmp, err := os.CreateTemp(dir, ".sovrel-secret-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := privatefile.RestrictOpen(tmp, 0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err = privatefile.Preserve(name, old, tmp); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	current, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !os.SameFile(old, current) || !old.ModTime().Equal(current.ModTime()) || old.Size() != current.Size() {
		return errors.New("private file changed during conversion; retry")
	}
	if err = os.Rename(tmp.Name(), name); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return durable.SyncDirectory(d)
}

func readFile(name string, private bool) ([]byte, error) {
	const max = 64 << 10
	stat, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file: %s", name)
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(stat, info) {
		return nil, fmt.Errorf("file changed while opening: %s", name)
	}
	if private {
		if err := privatefile.CheckOpen(f, info); err != nil {
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if len(data) > max {
		return nil, fmt.Errorf("key file too large: %s", name)
	}
	return data, err
}

func distinct(names ...string) error {
	seen := map[string]bool{}
	var existing []os.FileInfo
	for _, name := range names {
		if name == "" {
			return errors.New("key and vault paths must be specified")
		}
		abs, err := filepath.Abs(name)
		if err != nil {
			return err
		}
		if parent, e := filepath.EvalSymlinks(filepath.Dir(abs)); e == nil {
			abs = filepath.Join(parent, filepath.Base(abs))
		}
		if seen[abs] {
			return errors.New("key and vault paths must be distinct")
		}
		seen[abs] = true
		info, err := os.Stat(abs)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, other := range existing {
			if os.SameFile(info, other) {
				return errors.New("key and vault files must be distinct")
			}
		}
		existing = append(existing, info)
	}
	return nil
}
