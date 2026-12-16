package maint

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/webdav"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Volume is an immutable view of one authenticated snapshot. Only regular
// files, hard links and directories are exposed. A symlink can never target
// a file on the mounting machine.
type Volume struct {
	reader   *blockReader
	files    map[string]*model.Entry
	children map[string][]os.FileInfo
}
type fileDetails struct {
	name  string
	entry *model.Entry
}

func (d fileDetails) Name() string { return d.name }
func (d fileDetails) Size() int64 {
	if d.IsDir() {
		return 0
	}
	return d.entry.Size
}
func (d fileDetails) IsDir() bool { return d.entry.Kind == "dir" }
func (d fileDetails) Mode() os.FileMode {
	if d.IsDir() {
		return os.ModeDir | 0500
	}
	return 0400
}
func (d fileDetails) ModTime() time.Time { return d.entry.Mtime }
func (d fileDetails) Sys() any           { return nil }

func OpenVolume(ctx context.Context, s store.Store, v *vault.Vault, id string) (*Volume, error) {
	snap, err := engine.ReadSnapshot(ctx, s, v, id)
	if err != nil {
		return nil, err
	}
	c, err := readSelectedCatalog(ctx, s, v, "", snap, 2)
	if err != nil {
		c, err = readCatalog(ctx, s, v, 2)
		if err != nil {
			return nil, err
		}
	}
	byName, err := c.validateEntries(snap)
	if err != nil {
		return nil, err
	}
	vol := &Volume{reader: newBlockReader(s, v, c, 2), files: byName, children: map[string][]os.FileInfo{}}
	for name, e := range byName {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch e.Kind {
		case "symlink":
			delete(byName, name)
			continue
		case "hardlink":
			e = byName[e.Target]
			byName[name] = e
		}
		parent := path.Dir(name)
		vol.children[parent] = append(vol.children[parent], fileDetails{path.Base(name), e})
	}
	byName["."] = &model.Entry{Kind: "dir", Mtime: snap.Created}
	for _, entries := range vol.children {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	}
	return vol, nil
}

func (*Volume) Mkdir(context.Context, string, os.FileMode) error { return fs.ErrPermission }
func (*Volume) RemoveAll(context.Context, string) error          { return fs.ErrPermission }
func (*Volume) Rename(context.Context, string, string) error     { return fs.ErrPermission }
func (v *Volume) lookup(name string) (string, *model.Entry, error) {
	name = strings.TrimSuffix(strings.TrimPrefix(name, "/"), "/")
	if name == "" {
		name = "."
	}
	if !fs.ValidPath(name) {
		return "", nil, fs.ErrInvalid
	}
	entry := v.files[name]
	if entry == nil {
		return "", nil, fs.ErrNotExist
	}
	return name, entry, nil
}
func (v *Volume) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	name, e, err := v.lookup(name)
	if err != nil {
		return nil, err
	}
	return fileDetails{path.Base(name), e}, ctx.Err()
}
func (v *Volume) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	if flag != os.O_RDONLY {
		return nil, fs.ErrPermission
	}
	name, e, err := v.lookup(name)
	if err != nil {
		return nil, err
	}
	f := &volumeFile{ctx: ctx, info: fileDetails{path.Base(name), e}, reader: v.reader, children: v.children[name]}
	if len(e.Chunks) > 0 {
		f.ends = make([]int64, len(e.Chunks))
		var end int64
		for i, id := range e.Chunks {
			end += v.reader.c.chunks[id].size
			f.ends[i] = end
		}
	}
	return f, ctx.Err()
}

type volumeFile struct {
	ctx      context.Context
	info     fileDetails
	reader   *blockReader
	children []os.FileInfo
	ends     []int64
	offset   int64
}

func (f *volumeFile) Close() error               { return nil }
func (f *volumeFile) Stat() (os.FileInfo, error) { return f.info, f.ctx.Err() }
func (f *volumeFile) Write([]byte) (int, error)  { return 0, fs.ErrPermission }
func (f *volumeFile) Readdir(n int) ([]os.FileInfo, error) {
	if !f.info.IsDir() {
		return nil, fs.ErrInvalid
	}
	if n > 0 && len(f.children) == 0 {
		return nil, io.EOF
	}
	if n <= 0 || n > len(f.children) {
		n = len(f.children)
	}
	result := f.children[:n:n]
	f.children = f.children[n:]
	return result, f.ctx.Err()
}
func (f *volumeFile) Seek(offset int64, whence int) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = f.offset
	case io.SeekEnd:
		base = f.info.Size()
	default:
		return 0, fs.ErrInvalid
	}
	if offset < -base || offset > math.MaxInt64-base {
		return 0, fs.ErrInvalid
	}
	f.offset = base + offset
	return f.offset, nil
}
func (f *volumeFile) Read(p []byte) (int, error) {
	if f.info.IsDir() {
		return 0, fs.ErrInvalid
	}
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if f.offset >= f.info.Size() {
		return 0, io.EOF
	}
	idx := sort.Search(len(f.ends), func(i int) bool { return f.ends[i] > f.offset })
	if idx == len(f.ends) {
		return 0, io.ErrUnexpectedEOF
	}
	id := f.info.entry.Chunks[idx]
	loc := f.reader.c.chunks[id]
	pack, err := f.reader.readPack(f.ctx, loc.pack)
	if err != nil {
		return 0, err
	}
	data := pack[id]
	if int64(len(data)) != loc.size {
		return 0, errors.New("invalid snapshot chunk")
	}
	start := f.ends[idx] - loc.size
	n := copy(p, data[f.offset-start:])
	f.offset += int64(n)
	return n, nil
}
