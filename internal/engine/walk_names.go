package engine

import (
	"container/heap"
	"context"
	"encoding/binary"
	"io"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// Root.ReadDir on Unix eagerly stats and retains every entry before
// sorting. A single directory can have millions of small files. Keep only
// the sorted names until a batch actually needs the corresponding stats.
// Windows already gets metadata from directory enumeration, including
// reparse information. For narrow includes, keep filtering before sort.
func (s sourceDirectoryFS) walk(root *os.Root, start os.FileInfo, visit fs.WalkDirFunc) error {
	if runtime.GOOS == "windows" || len(s.includes) != 0 {
		return fs.WalkDir(s, ".", visit)
	}
	err := s.directory(root, ".", start, visit)
	if err == fs.SkipDir || err == fs.SkipAll {
		return nil
	}
	return err
}

func (s sourceDirectoryFS) directory(root *os.Root, rel string, info os.FileInfo, visit fs.WalkDirFunc) error {
	entry := fs.FileInfoToDirEntry(info)
	if err := visit(rel, entry, nil); err != nil {
		if err == fs.SkipDir {
			return nil
		}
		return err
	}
	err := s.children(root, rel, info, visit)
	if err == fs.SkipDir {
		return nil
	}
	return err
}

func (s sourceDirectoryFS) children(root *os.Root, rel string, info os.FileInfo, visit fs.WalkDirFunc) error {
	fail := func(err error) error { return visit(rel, fs.FileInfoToDirEntry(info), err) }
	// Anchor stat operations to the listed directory, without resolving
	// the entire parent path for each name. Bound open descriptors even
	// when the tree is very deep.
	dir := root
	prefix := ""
	list := "."
	if rel != "." {
		prefix = rel + "/"
		// Make the observed name an intermediate directory component.
		// A replacement FIFO must fail directory lookup before open.
		dirPath := prefix + "."
		if strings.Count(rel, "/") < 32 {
			child, err := root.OpenRoot(dirPath)
			if err != nil {
				return fail(err)
			}
			dir = child
			defer dir.Close()
		} else {
			list = dirPath
		}
	}
	f, err := dir.Open(list)
	if err != nil {
		return fail(err)
	}
	listed, err := f.Stat()
	if err == nil && !os.SameFile(info, listed) {
		err = errSourceChanged
	}
	if err != nil {
		f.Close()
		return fail(err)
	}
	consume := func(name string, item fs.FileInfo, err error) error {
		path := prefix + name
		if err != nil {
			return visit(path, nil, err)
		}
		if item.IsDir() {
			return s.directory(root, path, item, visit)
		}
		return visit(path, fs.FileInfoToDirEntry(item), nil)
	}
	if s.countOnly && list == "." {
		return s.countChildren(f, dir, prefix, consume, visit)
	}
	if list != "." {
		// Very deep paths use the original eager listing, with stats
		// pinned to the same descriptor as the read. Close it before
		// descending into another directory.
		items, err := f.Readdir(-1)
		f.Close()
		if err != nil {
			return fail(err)
		}
		slices.SortFunc(items, func(a, b fs.FileInfo) int { return strings.Compare(a.Name(), b.Name()) })
		for _, item := range items {
			if err := consume(item.Name(), item, nil); err != nil {
				return err
			}
		}
		return nil
	}
	names, err := readDirectoryNames(s.ctx, f)
	f.Close()
	if err != nil {
		return fail(err)
	}
	if s.parallelStat && (len(names.runs) > 0 || len(names.single) >= 1024) {
		return names.statBatches(s.ctx, dir, consume)
	}
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		name := names.next()
		if name == "" {
			return nil
		}
		item, err := dir.Lstat(name)
		if err := consume(name, item, err); err != nil {
			return err
		}
	}
}

// One helper can look up metadata while the caller handles the other
// half. Both finish before the first callback or a directory descent.
// Single-worker, delegated, paced and cautious scans retain serial lookup.
func (d *directoryNames) statBatches(ctx context.Context, dir *os.Root, consume func(string, fs.FileInfo, error) error) error {
	type lookup struct {
		name string
		info fs.FileInfo
		err  error
	}
	var batch [smallBatchSize]lookup
	lookupAll := func(rows []lookup) {
		for i := range rows {
			if ctx.Err() != nil {
				return
			}
			rows[i].info, rows[i].err = dir.Lstat(rows[i].name)
		}
	}
	var wg sync.WaitGroup
	for {
		n := 0
		for n < len(batch) {
			name := d.next()
			if name == "" {
				break
			}
			batch[n].name = name
			n++
		}
		if n == 0 {
			return ctx.Err()
		}
		wg.Go(func() { lookupAll(batch[:n/2]) })
		lookupAll(batch[n/2 : n])
		wg.Wait()
		for i := range n {
			if err := ctx.Err(); err != nil {
				return err
			}
			row := batch[i]
			batch[i] = lookup{}
			if err := consume(row.name, row.info, row.err); err != nil {
				return err
			}
		}
	}
}

const nameRunSize = 8192

type directoryNames struct {
	single []string
	runs   nameRuns
}

func readDirectoryNames(ctx context.Context, f *os.File) (directoryNames, error) {
	var names directoryNames
	for {
		if err := ctx.Err(); err != nil {
			return directoryNames{}, err
		}
		entries, err := f.Readdirnames(nameRunSize)
		if err != nil && err != io.EOF {
			return directoryNames{}, err
		}
		if len(entries) > 0 {
			slices.Sort(entries)
			if len(names.single) > 0 {
				names.runs = append(names.runs, encodeNames(names.single))
				names.single = nil
			}
			if len(names.runs) == 0 {
				names.single = entries
			} else {
				names.runs = append(names.runs, encodeNames(entries))
			}
		}
		if err != nil {
			break
		}
	}
	heap.Init(&names.runs)
	return names, nil
}

// Encode each sorted run with front coding. Memory still scales with
// the distinct suffixes, but only one complete name per run survives
// the merge. Nothing is staged on disk or in a source directory.
type nameRun struct {
	head string
	tail []byte
}

func encodeNames(entries []string) nameRun {
	size := 0
	for _, s := range entries {
		size += len(s) + 2
	}
	data := make([]byte, 0, size)
	prev := entries[0]
	for _, s := range entries[1:] {
		n := 0
		for n < len(prev) && n < len(s) && s[n] == prev[n] {
			n++
		}
		data = binary.AppendUvarint(data, uint64(n))
		data = binary.AppendUvarint(data, uint64(len(s)-n))
		data = append(data, s[n:]...)
		prev = s
	}
	if len(data) < cap(data)*3/4 {
		data = slices.Clone(data)
	}
	return nameRun{entries[0], data}
}

type nameRuns []nameRun

func (r nameRuns) Len() int           { return len(r) }
func (r nameRuns) Less(i, j int) bool { return r[i].head < r[j].head }
func (r nameRuns) Swap(i, j int)      { r[i], r[j] = r[j], r[i] }
func (r *nameRuns) Push(v any)        { *r = append(*r, v.(nameRun)) }
func (r *nameRuns) Pop() any {
	n := len(*r) - 1
	last := (*r)[n]
	(*r)[n] = nameRun{}
	*r = (*r)[:n]
	return last
}

func (d *directoryNames) next() string {
	if len(d.single) > 0 {
		name := d.single[0]
		d.single[0] = ""
		d.single = d.single[1:]
		return name
	}
	if len(d.runs) == 0 {
		return ""
	}
	top := &d.runs[0]
	name := top.head
	if len(top.tail) == 0 {
		heap.Pop(&d.runs)
	} else {
		n, k := binary.Uvarint(top.tail)
		m, l := binary.Uvarint(top.tail[k:])
		tail := top.tail[k+l:]
		top.head = name[:n] + string(tail[:m])
		top.tail = tail[m:]
		heap.Fix(&d.runs, 0)
	}
	return name
}
