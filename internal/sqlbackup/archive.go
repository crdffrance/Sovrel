package sqlbackup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// Only coordinated baselines and sealed, checksummed v4 logs are eligible.
// An archive always starts with the file named in the dump. Sequence holes
// must abort the run, never downgrade it into a partial restore point.
type replayIndex struct {
	Version                  int
	Engine, Database, Prefix string
	First, Last              int
	Position                 int64
	ServerID, ClosedAt       uint32
}

var coordinates = regexp.MustCompile(`(?m)^-- CHANGE (?:MASTER TO MASTER|REPLICATION SOURCE TO SOURCE)_LOG_FILE='([a-zA-Z0-9_][a-zA-Z0-9_.-]{0,80})\.([0-9]{6,9})', (?:MASTER|SOURCE)_LOG_POS=([0-9]+);\r?$`)

func (i replayIndex) name(n int) string { return fmt.Sprintf("%s.%06d", i.Prefix, n) }

func baseline(f io.ReaderAt, size int64, engine, db string) (replayIndex, error) {
	var idx replayIndex
	front := make([]byte, min(size, 256<<10))
	if _, e := f.ReadAt(front, 0); e != nil {
		return idx, e
	}
	m := coordinates.FindAllSubmatch(front, 2)
	if len(m) != 1 {
		return idx, errors.New("baseline requires exactly one commented binary log coordinate near the beginning")
	}
	first, e := strconv.Atoi(string(m[0][2]))
	if e != nil || first <= 0 || first > 999999998 {
		return idx, errors.New("invalid initial log number")
	}
	position, e := strconv.ParseInt(string(m[0][3]), 10, 64)
	if e != nil || position < 4 || position > 1<<32-1 {
		return idx, errors.New("invalid initial log position")
	}
	idx = replayIndex{Version: 1, Engine: engine, Database: db, Prefix: string(m[0][1]), First: first, Position: position}
	if idx.name(first) != idx.Prefix+"."+string(m[0][2]) {
		return idx, errors.New("noncanonical binary log name")
	}
	if !bytes.Contains(front, []byte("USE `"+db+"`;")) {
		return idx, errors.New("baseline must include USE for the selected database (use --databases)")
	}
	tail := make([]byte, min(size, 512))
	if _, e = f.ReadAt(tail, size-int64(len(tail))); e != nil {
		return idx, e
	}
	tail = bytes.TrimSpace(tail)
	if !bytes.HasPrefix(bytes.TrimSpace(tail[bytes.LastIndexByte(tail, '\n')+1:]), []byte("-- Dump completed")) {
		return idx, errors.New("baseline is missing its dump completion footer")
	}
	return idx, nil
}

func regularFile(p string) (*os.File, os.FileInfo, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return nil, nil, errors.New("expected a nonempty regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		f.Close()
		return nil, nil, errors.New("archive file changed on open")
	}
	return f, actual, nil
}

func PlanArchive(ctx context.Context, db model.Database) ([]model.ArchiveFile, []byte, error) {
	if err := ValidateScope(db); err != nil {
		return nil, nil, err
	}
	if db.PITRBase == "" {
		return nil, nil, errors.New("baseline path required")
	}
	base, st, err := regularFile(db.PITRBase)
	if err != nil {
		return nil, nil, err
	}
	idx, err := baseline(base, st.Size(), db.Engine, db.Name)
	base.Close()
	if err != nil {
		return nil, nil, err
	}
	members := []model.ArchiveFile{{Path: db.PITRBase, Name: "base.sql", Scope: fmt.Sprintf("base:%s:%s:%d", db.Name, idx.name(idx.First), idx.Position), Size: st.Size(), ModTime: st.ModTime(), Validate: func(ctx context.Context, r io.ReaderAt) error {
		check, e := baseline(r, st.Size(), db.Engine, db.Name)
		if e != nil {
			return e
		}
		if check.Prefix != idx.Prefix || check.First != idx.First || check.Position != idx.Position {
			return errors.New("baseline coordinates changed")
		}
		return ctx.Err()
	}}}
	names, err := os.ReadDir(db.BinlogDir)
	if err != nil {
		return nil, nil, err
	}
	highest := 0
	for _, entry := range names {
		suffix, ok := strings.CutPrefix(entry.Name(), idx.Prefix+".")
		if !ok {
			continue
		}
		n, e := strconv.ParseUint(suffix, 10, 30)
		if e == nil && entry.Name() == idx.name(int(n)) {
			highest = max(highest, int(n))
		}
	}
	idx.Last = highest - 1
	if idx.Last < idx.First {
		return nil, nil, errors.New("no closed binary logs available since the baseline, wait for a rotation")
	}
	if idx.Last-idx.First >= 4096 {
		return nil, nil, errors.New("archive exceeds 4096 logs, start a new coordinated baseline")
	}
	for n := idx.First; n <= idx.Last; n++ {
		if e := ctx.Err(); e != nil {
			return nil, nil, e
		}
		name := idx.name(n)
		p := filepath.Join(db.BinlogDir, name)
		f, info, e := regularFile(p)
		if e != nil {
			return nil, nil, fmt.Errorf("missing or unreadable binary log %s: %w", name, e)
		}
		var header [23]byte
		_, e = f.ReadAt(header[:], 0)
		var closed uint32
		if e == nil {
			closed, e = closingTime(f, info.Size(), idx.name(n+1))
		}
		if e == nil && (closed == 0 || closed < idx.ClosedAt) {
			f.Close()
			return nil, nil, errors.New("binary log closing timestamps are not ordered")
		}
		idx.ClosedAt = closed
		f.Close()
		if e != nil || string(header[:4]) != "\xfebin" || header[8] != 15 || header[21]&1 != 0 {
			return nil, nil, fmt.Errorf("expected a closed v4 binary log: %s", name)
		}
		server := binary.LittleEndian.Uint32(header[9:13])
		if n == idx.First {
			idx.ServerID = server
		}
		if server == 0 || server != idx.ServerID {
			return nil, nil, errors.New("binary log server identity changed")
		}
		members = append(members, model.ArchiveFile{Path: p, Name: name, Scope: fmt.Sprintf("binlog-crc-v2:%s:%d:%d:%s:%d", db.Engine, closed, server, name, idx.start(n)), Size: info.Size(), ModTime: info.ModTime(), Validate: func(ctx context.Context, r io.ReaderAt) error {
			_, end, e := idx.inspect(ctx, r, info.Size(), n)
			if e == nil && end != closed {
				return errors.New("binary log closing time changed")
			}
			return e
		}, ValidateStream: func(ctx context.Context, r io.Reader) error {
			_, end, e := idx.inspectStream(ctx, r, info.Size(), n)
			if e == nil && end != closed {
				return errors.New("binary log closing time changed")
			}
			return e
		}})
	}
	data, e := json.Marshal(idx)
	return members, data, e
}

func (i replayIndex) start(n int) int64 {
	if n == i.First {
		return i.Position
	}
	return 4
}

// Scan events in bounded memory, including large row events. A position in
// the middle of an event, truncated tail or foreign rotation fails closed.
func (i replayIndex) inspect(ctx context.Context, f io.ReaderAt, size int64, n int) (uint32, uint32, error) {
	return i.inspectStream(ctx, io.NewSectionReader(f, 0, size), size, n)
}

func (i replayIndex) inspectStream(ctx context.Context, f io.Reader, size int64, n int) (uint32, uint32, error) {
	var first, last uint32
	var magic [4]byte
	if _, e := io.ReadFull(f, magic[:]); e != nil || string(magic[:]) != "\xfebin" {
		return 0, 0, errors.New("invalid binlog magic")
	}
	r := bufio.NewReaderSize(io.LimitReader(f, size-4), 128<<10)
	buf := make([]byte, 64<<10)
	crc := crc32.NewIEEE()
	var head [19]byte
	var sum [4]byte
	boundary := false
	for off := int64(4); off < size; {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return 0, 0, err
		}
		le := binary.LittleEndian
		length := int64(le.Uint32(head[9:13]))
		kind := head[4]
		// MariaDB can use zero log_pos for events within a group.
		// Length, CRC and the closing event still cover the whole log.
		next := int64(le.Uint32(head[13:17]))
		grouped := i.Engine == "mariadb" && next == 0 && off > 4 && off+length < size
		if length < 23 || length > size-off || !grouped && next != off+length {
			return 0, 0, fmt.Errorf("invalid event at byte %d (type %d, length %d, next %d, size %d)", off, kind, length, le.Uint32(head[13:17]), size)
		}
		if off == 4 && (kind != 15 || head[17]&1 != 0 || le.Uint32(head[5:9]) != i.ServerID) {
			return 0, 0, errors.New("missing closed log format descriptor")
		}
		if off == i.start(n) {
			boundary = true
			first = le.Uint32(head[:4])
		}
		crc.Reset()
		crc.Write(head[:])
		for left := length - 23; left > 0; {
			if err := ctx.Err(); err != nil {
				return 0, 0, err
			}
			chunk := buf[:min(int64(len(buf)), left)]
			if _, e := io.ReadFull(r, chunk); e != nil {
				return 0, 0, e
			}
			crc.Write(chunk)
			left -= int64(len(chunk))
		}
		if _, e := io.ReadFull(r, sum[:]); e != nil || le.Uint32(sum[:]) != crc.Sum32() {
			return 0, 0, fmt.Errorf("CRC32 verification failed in %s at byte %d", i.name(n), off)
		}
		off += length
		if off == size {
			if kind == 4 {
				expected := i.name(n + 1)
				if length != int64(31+len(expected)) || le.Uint64(buf[:8]) != 4 || string(buf[8:8+len(expected)]) != expected {
					return 0, 0, errors.New("unexpected binary log rotation target")
				}
			} else if kind != 3 {
				return 0, 0, errors.New("binary log has no closing event")
			}
			last = le.Uint32(head[:4])
		}
	}
	if n == i.Last && last != i.ClosedAt {
		return 0, 0, errors.New("closing timestamp does not match the archive")
	}
	if !boundary || last == 0 {
		return 0, 0, errors.New("log does not contain the baseline position or a dated end event")
	}
	return first, last, nil
}

// Read only the fixed-size closing event for the summary, even on cache hits.
// inspect also authenticates the position within the event stream before use.
func closingTime(f io.ReaderAt, size int64, next string) (uint32, error) {
	le := binary.LittleEndian
	for _, length := range []int{31 + len(next), 23} {
		if size < int64(length+27) {
			continue
		}
		buf := make([]byte, length)
		if _, err := f.ReadAt(buf, size-int64(length)); err != nil {
			return 0, err
		}
		if int(le.Uint32(buf[9:])) != length || int64(le.Uint32(buf[13:])) != size || le.Uint32(buf[length-4:]) != crc32.ChecksumIEEE(buf[:length-4]) {
			continue
		}
		if length == 23 && buf[4] != 3 || length != 23 && (buf[4] != 4 || le.Uint64(buf[19:]) != 4 || string(buf[27:length-4]) != next) {
			continue
		}
		if ts := le.Uint32(buf); ts != 0 {
			return ts, nil
		}
	}
	return 0, errors.New("invalid or undated binary log end")
}

func ArchiveCutoff(data []byte) (time.Time, error) {
	var idx replayIndex
	if err := json.Unmarshal(data, &idx); err != nil || idx.ClosedAt == 0 {
		return time.Time{}, errors.New("missing archive cutoff")
	}
	return time.Unix(int64(idx.ClosedAt), 0).UTC(), nil
}

// CheckArchive validates the coordinates, event boundaries and checksums
// without writing to the destination or touching the live database.
func CheckArchive(ctx context.Context, members []model.ArchiveFile) error {
	if len(members) < 2 {
		return errors.New("incomplete binlog archive")
	}
	for _, m := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, st, err := regularFile(m.Path)
		if err != nil {
			return err
		}
		if st.Size() != m.Size || !st.ModTime().Equal(m.ModTime) || m.Validate == nil {
			f.Close()
			return fmt.Errorf("archive input changed: %s", m.Name)
		}
		err = m.Validate(ctx, f)
		end, statErr := os.Lstat(m.Path)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", m.Name, err)
		}
		if statErr != nil || !os.SameFile(st, end) || end.Size() != st.Size() || !end.ModTime().Equal(st.ModTime()) {
			return fmt.Errorf("archive input changed: %s", m.Name)
		}
	}
	return ctx.Err()
}
