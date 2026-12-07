package maint

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// anchor opens each path component without following links. All names below
// the returned descriptor are single components, including during metadata work.
func anchor(root *os.Root, dir string, create bool) (*os.File, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	if dir == "." {
		return f, nil
	}
	for part := range strings.SplitSeq(dir, "/") {
		flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		fd, e := unix.Openat(int(f.Fd()), part, flags, 0)
		if errors.Is(e, unix.ENOENT) && create {
			e = unix.Mkdirat(int(f.Fd()), part, 0700)
			if e == nil || errors.Is(e, unix.EEXIST) {
				fd, e = unix.Openat(int(f.Fd()), part, flags, 0)
			}
		}
		f.Close()
		if e != nil {
			return nil, fmt.Errorf("open directory %q: %w", dir, e)
		}
		f = os.NewFile(uintptr(fd), part)
	}
	return f, nil
}

func setTimes(parent *os.File, name string, entry model.Entry) error {
	t := unix.Timespec{Sec: entry.Mtime.Unix(), Nsec: int64(entry.Mtime.Nanosecond())}
	return unix.UtimesNanoAt(int(parent.Fd()), name, []unix.Timespec{t, t}, unix.AT_SYMLINK_NOFOLLOW)
}

func fileMetadata(parent *os.File, name string, f *os.File, e model.Entry) error {
	if os.Geteuid() == 0 {
		if err := f.Chown(e.UID, e.GID); err != nil {
			return err
		}
	}
	if err := f.Chmod(os.FileMode(e.Mode)); err != nil {
		return err
	}
	return setTimes(parent, name, e)
}

type cachedPack struct {
	id     string
	chunks map[string][]byte
}

type blockReader struct {
	ctx context.Context
	s   store.Store
	v   *vault.Vault
	c   *catalog
	// Most recently used first. Each v1 pack holds at most 10 MiB of chunk payload.
	packs [4]cachedPack
}

func (r *blockReader) readPack(id string) (map[string][]byte, error) {
	for i, pack := range r.packs {
		if pack.id == id {
			copy(r.packs[1:i+1], r.packs[:i])
			r.packs[0] = pack
			return pack.chunks, nil
		}
	}
	last := len(r.packs) - 1
	r.packs[last] = cachedPack{}
	chunks, err := r.c.readPack(r.ctx, r.s, r.v, id)
	if err != nil {
		return nil, err
	}
	copy(r.packs[1:], r.packs[:last])
	r.packs[0] = cachedPack{id, chunks}
	return chunks, nil
}

func (r *blockReader) file(parent *os.File, name string, e model.Entry) error {
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := ".sovrel-restore-" + hex.EncodeToString(suffix[:])
	dirfd := int(parent.Fd())
	fd, err := unix.Openat(dirfd, tmp, unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_WRONLY|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	out := os.NewFile(uintptr(fd), tmp)
	defer unix.Unlinkat(dirfd, tmp, 0)
	defer out.Close()
	for _, id := range e.Chunks {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		loc := r.c.chunks[id]
		chunks, err := r.readPack(loc.pack)
		if err != nil {
			return failIntegrity(r.ctx, r.s, r.v, err)
		}
		data := chunks[id]
		if int64(len(data)) != loc.size {
			return failIntegrity(r.ctx, r.s, r.v, fmt.Errorf("missing chunk %s", id))
		}
		if _, err := out.Write(data); err != nil {
			return err
		}
	}
	if err := fileMetadata(parent, tmp, out, e); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	// Linkat publishes the whole verified file with a no-replace guarantee.
	return unix.Linkat(dirfd, tmp, dirfd, name, 0)
}

// Restore keeps archive root aliases under dest, even for one selected file.
// Existing target entries are never overwritten.
func Restore(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest string) error {
	if dest == "" {
		return errors.New("restore destination is required")
	}
	if selection == "." {
		selection = ""
	}
	if selection != "" && !validPath(selection) {
		return fmt.Errorf("invalid archive selection %q", selection)
	}
	snap, err := engine.ReadSnapshot(ctx, s, v, id)
	if err != nil {
		return err
	}
	c, err := readCatalog(ctx, s, v)
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	entries, err := c.validateEntries(snap)
	if err != nil {
		return failIntegrity(ctx, s, v, err)
	}
	if selection != "" && entries[selection] == nil {
		return fmt.Errorf("path %q does not exist in snapshot", selection)
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dest)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("destination must be a real directory")
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	names := make([]string, 0, len(entries))
	for name := range entries {
		if selection == "" || selection == name || strings.HasPrefix(name, selection+"/") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		parent, err := anchor(root, path.Dir(name), false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		var st unix.Stat_t
		err = unix.Fstatat(int(parent.Fd()), path.Base(name), &st, unix.AT_SYMLINK_NOFOLLOW)
		parent.Close()
		if err == nil {
			return fmt.Errorf("refusing to overwrite %q", name)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	r := blockReader{ctx: ctx, s: s, v: v, c: c}
	materialized := make(map[string]string)
	var dirs []string
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := entries[name]
		parent, err := anchor(root, path.Dir(name), true)
		if err != nil {
			return err
		}
		base := path.Base(name)
		dirfd := int(parent.Fd())
		switch e.Kind {
		case "dir":
			err = unix.Mkdirat(dirfd, base, 0700)
			dirs = append(dirs, name)
		case "symlink":
			err = unix.Symlinkat(e.Target, dirfd, base)
			if err == nil && os.Geteuid() == 0 {
				err = unix.Fchownat(dirfd, base, e.UID, e.GID, unix.AT_SYMLINK_NOFOLLOW)
			}
			if err == nil {
				err = setTimes(parent, base, *e)
			}
		case "file", "hardlink":
			canonical := name
			if e.Kind == "hardlink" {
				canonical = e.Target
			}
			if previous, ok := materialized[canonical]; ok {
				var from *os.File
				from, err = anchor(root, path.Dir(previous), false)
				if err == nil {
					err = unix.Linkat(int(from.Fd()), path.Base(previous), dirfd, base, 0)
					from.Close()
				}
			} else {
				err = r.file(parent, base, *entries[canonical])
				if err == nil {
					materialized[canonical] = name
				}
			}
		}
		parent.Close()
		if err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	// Apply directory modes and timestamps only after all children exist.
	slices.Reverse(dirs)
	for _, name := range dirs {
		parent, err := anchor(root, path.Dir(name), false)
		if err != nil {
			return err
		}
		dir, err := anchor(root, name, false)
		if err == nil {
			err = fileMetadata(parent, path.Base(name), dir, *entries[name])
			dir.Close()
		}
		parent.Close()
		if err != nil {
			return fmt.Errorf("restore directory metadata %s: %w", name, err)
		}
	}
	return nil
}
