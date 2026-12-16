package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"path"
	"sovrel.local/sovrel/internal/model"
	"strings"
)

// Only digests are cached. An alert lives in the authenticated manifest,
// independently of the cache, even after subsequent normal backups.
type changeIndex struct {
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
	x.rows = make([]byte, 0, len(data))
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
		if err != nil || len(data)%24 != 0 {
			return errors.New("invalid change index")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	x.load(data)
	b.changes = x
	return nil
}
func (b *writer) saveChanges() error {
	x := b.changes
	if x == nil || b.snap.OmittedEntries() != 0 {
		return nil
	}
	data, err := b.v.Seal("changes/"+x.key, x.rows)
	if err != nil {
		return err
	}
	_, err = b.cache.db.ExecContext(b.ctx, "INSERT OR REPLACE INTO change_index(id,data) VALUES(?,?)", x.key, data)
	return err
}
