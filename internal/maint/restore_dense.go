package maint

import (
	"context"
	"encoding/hex"
	"math"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
)

const (
	maxDenseFiles = 16384
	maxDenseBytes = 16 << 20
	maxDenseFile  = maxDenseBytes / 32
	minDenseFiles = 128
)

// Keep a compact, lossless description of common single-chunk files until
// their directory is ready. Directory entries stay in the normal namespace.
// This is an in-memory representation only. No path or chunk ID is shortened.
type denseFile struct {
	id                              chunkID
	sec                             int64
	nsec, mode, uid, gid, size, ref uint32
}

type denseFolder struct {
	names []string
	files []denseFile
	bytes int64
}

type denseTree struct {
	folders map[string]*denseFolder
	order   []string
	last    string
	count   int
	bytes   int64
}

// The sorted prefix proves uniqueness. Every file must be a direct child
// of the most recently visited directory, which cannot have subdirectories.
// A different layout is expanded before normal namespace checking continues.
func (d *denseTree) add(e *model.Entry, dirs map[string]*model.Entry) bool {
	if len(e.Attributes) != 0 || e.Path <= d.last || !validPath(e.Path) {
		return false
	}
	sep := strings.LastIndexByte(e.Path, '/')
	parent := ""
	if sep >= 0 {
		parent = e.Path[:sep]
		if dirs[parent] == nil || (e.Kind == "dir" && d.folders[parent] != nil) {
			return false
		}
	}
	if e.Kind == "dir" {
		if len(d.order) > 0 && len(d.folders[d.order[len(d.order)-1]].files) < minDenseFiles {
			return false
		}
		if len(e.Chunks) != 0 {
			return false
		}
		copy := *e
		dirs[e.Path] = &copy
		d.last = e.Path
		return true
	}
	if e.Kind != "file" || parent == "" || !strings.Contains(parent, "/") ||
		len(e.Chunks) != 1 || len(e.PackRefs) != 1 || e.Size <= 0 || e.Size > maxDenseFile ||
		e.Mode&0400 == 0 || uint64(e.UID) > math.MaxUint32 || uint64(e.GID) > math.MaxUint32 || e.Target != "" || e.Mtime.Location() != time.UTC {
		return false
	}
	id, ok := decodeChunk(e.Chunks[0])
	if !ok {
		return false
	}
	group := d.folders[parent]
	if group == nil {
		if d.last != parent {
			return false
		}
		group = &denseFolder{}
		d.folders[parent] = group
		d.order = append(d.order, parent)
	} else if d.last != group.names[len(group.names)-1] {
		return false
	}
	if len(group.files) >= maxDenseFiles || e.Size > maxDenseBytes-group.bytes {
		return false
	}
	// Grow only after the new directory has proved large enough. A run
	// of tiny directories must not inherit a large capacity.
	if len(group.files) == minDenseFiles && len(d.order) > 1 {
		n := min(4096, len(d.folders[d.order[len(d.order)-2]].files))
		if n > cap(group.files) {
			group.files = append(make([]denseFile, 0, n), group.files...)
			group.names = append(make([]string, 0, n), group.names...)
		}
	}
	group.names = append(group.names, e.Path)
	group.files = append(group.files, denseFile{id: id, sec: e.Mtime.Unix(), nsec: uint32(e.Mtime.Nanosecond()), mode: e.Mode, uid: uint32(e.UID), gid: uint32(e.GID), size: uint32(e.Size), ref: e.PackRefs[0]})
	group.bytes += e.Size
	d.count++
	d.bytes += e.Size
	d.last = e.Path
	return true
}

func (r *denseFile) entry(name string, chunk []string) model.Entry {
	chunk[0] = hex.EncodeToString(r.id[:])
	e := r.metadata(name)
	e.Chunks = chunk
	return e
}
func (r *denseFile) metadata(name string) model.Entry {
	return model.Entry{Path: name, Kind: "file", Size: int64(r.size), Mode: r.mode, UID: int(r.uid), GID: int(r.gid),
		Mtime: time.Unix(r.sec, int64(r.nsec)).UTC()}
}

func (f *denseFolder) expand(entries map[string]*model.Entry) {
	rows := make([]model.Entry, len(f.files))
	ids := make([]string, len(rows))
	refs := make([]uint32, len(rows))
	for i, r := range f.files {
		refs[i] = r.ref
		rows[i] = r.entry(f.names[i], ids[i:i+1:i+1])
		rows[i].PackRefs = refs[i : i+1 : i+1]
		entries[f.names[i]] = &rows[i]
	}
}

func (d *denseTree) expand(ctx context.Context, entries map[string]*model.Entry) error {
	for _, name := range d.order {
		if err := ctx.Err(); err != nil {
			return err
		}
		d.folders[name].expand(entries)
		delete(d.folders, name)
	}
	*d = denseTree{}
	return nil
}

// Validate every size against an authenticated catalog before preflight.
// Missing hints and stale indexes take the ordinary discovery path.
func (d *denseTree) matches(ctx context.Context, c *catalog) bool {
	for _, dir := range d.order {
		if ctx.Err() != nil {
			return false
		}
		for _, row := range d.folders[dir].files {
			loc, ok := c.findKey(row.id)
			if !ok || loc.size != int64(row.size) {
				return false
			}
		}
	}
	return true
}
