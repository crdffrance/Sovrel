package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"

	"sovrel.local/sovrel/internal/model"
)

// Only digests are cached. An alert lives in the authenticated manifest,
// independently of the cache, even after subsequent normal backups.
type changeIndex struct {
	pages                 [][]byte
	key                   string
	previous              map[uint64]uint64
	rows                  []byte
	extensions            map[uint64]int
	added, changed, count int
	highChanged           int
	suffixes              map[uint64]uint64
	noteCopies            map[uint64]int
	sampled, random       bool
}

func shortHash(s string) uint64 {
	d := sha256.Sum256([]byte(s))
	return binary.LittleEndian.Uint64(d[:])
}

// Inspect only bytes already read by the backup. A uniform sample alone
// cannot distinguish compressed files from ciphertext.
func (x *changeIndex) sample(data []byte) {
	if x.sampled {
		return
	}
	x.sampled = true
	x.random = highEntropy(data)
}
func (x *changeIndex) add(e model.Entry) {
	if e.Kind != "file" && e.Kind != "hardlink" {
		return
	}
	name := shortHash(e.Path)
	content := shortHash(strings.Join(e.Chunks, "") + e.Target)
	ext := shortHash(strings.ToLower(path.Ext(e.Path)))
	if len(x.rows) == changePageSize {
		x.pages = append(x.pages, x.rows)
		x.rows = make([]byte, 0, changePageSize)
	}
	x.rows = binary.LittleEndian.AppendUint64(x.rows, name)
	x.rows = binary.LittleEndian.AppendUint64(x.rows, content)
	x.rows = binary.LittleEndian.AppendUint64(x.rows, ext)
	if old, ok := x.previous[name]; !ok {
		x.added++
		// Look for a common suffix appended to multiple existing names,
		// including on small trees where the percentage-only test is noisy.
		// Retain digests only. The original must still be missing at the end.
		if x.count >= 8 && e.Kind == "file" {
			suffix := path.Ext(e.Path)
			if suffix != "" {
				original := shortHash(strings.TrimSuffix(e.Path, suffix))
				if old, ok := x.previous[original]; ok && old != content {
					if x.suffixes == nil {
						x.suffixes = make(map[uint64]uint64)
					}
					x.suffixes[original] = ext
				}
			}
			if e.Size > 0 && e.Size <= 64<<10 {
				switch strings.ToLower(suffix) {
				case ".txt", ".md", ".htm", ".html":
					if x.noteCopies == nil {
						x.noteCopies = make(map[uint64]int)
					}
					x.noteCopies[shortHash(path.Base(e.Path)+"\x00"+strings.Join(e.Chunks, ""))]++
				}
			}
		}
	} else if old != content {
		x.changed++
		if x.random && e.Kind == "file" {
			x.highChanged++
		}
	}
	delete(x.previous, name)
	x.extensions[ext]++
}
func (x *changeIndex) load(data []byte) {
	x.count = len(data) / 24
	x.previous = make(map[uint64]uint64, x.count)
	x.extensions = make(map[uint64]int)
	x.rows = make([]byte, 0, min(len(data), changePageSize))
	x.loadRows(data)
}
func (x *changeIndex) loadRows(data []byte) {
	for len(data) >= 24 {
		x.previous[binary.LittleEndian.Uint64(data)] = binary.LittleEndian.Uint64(data[8:])
		x.extensions[binary.LittleEndian.Uint64(data[16:])]--
		data = data[24:]
	}
}
func (x *changeIndex) warning() string {
	if len(x.suffixes) >= 6 {
		bySuffix := make(map[uint64]int)
		for original, suffix := range x.suffixes {
			if _, gone := x.previous[original]; gone {
				bySuffix[suffix]++
			}
		}
		for _, n := range bySuffix {
			if n >= 6 && (n >= 25 || n*100 >= 20*x.count) {
				return fmt.Sprintf("Unusual changes compared with %d files: %d missing originals have changed copies with the same added extension. Cleanup paused pending review.", x.count, n)
			}
		}
	}
	if x.changed+len(x.previous) >= 6 {
		for _, n := range x.noteCopies {
			if n >= 5 {
				return fmt.Sprintf("Unusual changes compared with %d files: an identical new document appeared in %d folders while files changed or disappeared. Cleanup paused pending review.", x.count, n)
			}
		}
	}
	if x.count >= 20 && x.highChanged >= 10 && x.highChanged*100 >= 15*x.count {
		return fmt.Sprintf("Unusual changes compared with %d files: %d modified files have high entropy. Check for unexpected encryption or compression. Cleanup paused pending review.", x.count, x.highChanged)
	}
	if x.count < 100 {
		return ""
	}
	missing := len(x.previous)
	surge := 0
	for _, n := range x.extensions {
		surge = max(surge, n)
	}
	if missing*100 >= 30*x.count || x.changed*100 >= 60*x.count || (missing*100 >= 10*x.count && surge*100 >= 10*x.count) {
		return fmt.Sprintf("Unusual changes compared with %d files: %d missing, %d changed, %d added, largest extension increase %d. Cleanup paused pending review.", x.count, missing, x.changed, x.added, surge)
	}
	return ""
}
func (b *writer) beginChanges(ctx context.Context) error {
	x := &changeIndex{key: b.v.ID("change-index", []byte(b.snap.Host+"\x00"+b.snap.Job))}
	var data []byte
	err := b.cache.tx.QueryRowContext(ctx, "SELECT data FROM change_index WHERE id=?", x.key).Scan(&data)
	if err == nil {
		data, err = b.v.Open("changes/"+x.key, data)
		if err != nil {
			return errors.New("invalid change index")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if len(data)%24 == 0 {
		x.load(data)
	} else if err := b.loadChangePages(ctx, x, data); err != nil {
		return err
	}
	b.changes = x
	return nil
}
func (b *writer) saveChanges() error {
	x := b.changes
	if x == nil || b.snap.OmittedEntries() != 0 {
		return nil
	}
	tx, err := b.cache.db.BeginTx(b.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(b.ctx, "DELETE FROM change_pages WHERE job=?", x.key); err != nil {
		return err
	}
	record := x.rows
	if len(x.pages) > 0 {
		// Bind each page to this generation, job and position. Never expose a
		// new baseline until every page and the authenticated header commit.
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		generation := hex.EncodeToString(nonce[:])
		record = []byte(changeHeader + generation)
		record = binary.LittleEndian.AppendUint64(record, uint64(len(x.pages))*changePageSize+uint64(len(x.rows)))
		for i, page := range append(x.pages, x.rows) {
			encrypted, err := b.v.Seal(changeDomain(x.key, generation, i), page)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(b.ctx, "INSERT INTO change_pages(job,part,data) VALUES(?,?,?)", x.key, i, encrypted); err != nil {
				return err
			}
		}
	}
	data, err := b.v.Seal("changes/"+x.key, record)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(b.ctx, "INSERT OR REPLACE INTO change_index(id,data) VALUES(?,?)", x.key, data); err != nil {
		return err
	}
	return tx.Commit()
}

// A legacy baseline is exactly 24 bytes per file. Keep that representation
// for small jobs. A 44-million-file baseline exceeds SQLite's single-value
// limit. Only the local cache uses this format, never the backup repository.
const changePageSize = 24 * (1 << 18)
const changeHeader = "paged-v1:"

func changeDomain(job, generation string, i int) string {
	return fmt.Sprintf("change-page/%s/%s/%d", job, generation, i)
}
func (b *writer) loadChangePages(ctx context.Context, x *changeIndex, record []byte) error {
	invalid := errors.New("invalid change index")
	if len(record) != len(changeHeader)+32+8 || string(record[:len(changeHeader)]) != changeHeader {
		return invalid
	}
	generation := string(record[len(changeHeader) : len(record)-8])
	remaining := binary.LittleEndian.Uint64(record[len(record)-8:])
	if remaining <= changePageSize || remaining%24 != 0 {
		return invalid
	}
	x.load(nil)
	for i := 0; remaining > 0; i++ {
		var raw []byte
		if err := b.cache.tx.QueryRowContext(ctx, "SELECT data FROM change_pages WHERE job=? AND part=?", x.key, i).Scan(&raw); err != nil {
			return fmt.Errorf("load change index: %w", err)
		}
		data, err := b.v.Open(changeDomain(x.key, generation, i), raw)
		if err != nil || uint64(len(data)) != min(remaining, uint64(changePageSize)) {
			return invalid
		}
		x.count += len(data) / 24
		x.loadRows(data)
		remaining -= uint64(len(data))
	}
	return nil
}
