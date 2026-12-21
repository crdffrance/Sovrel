package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

var errChangeInvalid = errors.New("invalid change index")

// An authenticated v2 header holds the logical byte count followed by two
// 16-byte generation tokens per page. An all-zero patch token means no patch.
// The length (17 + 32*n) is never divisible by 24, so an older reader cannot
// mistake it for a single-record baseline. Only the local cache uses v2.
const (
	changeHeaderV2 = "paged-v2:"
	changeRowBytes = 24
	changePatchRow = 4 + changeRowBytes
	changeRefBytes = 32
)

type changeToken [16]byte

func (t changeToken) id() string { return hex.EncodeToString(t[:]) }

type changeRef struct {
	base, patch changeToken
}

func (r changeRef) patchDomain(key string, part int) string {
	return fmt.Sprintf("change-patch/%s/%s/%s/%d", key, r.base.id(), r.patch.id(), part)
}

type changePage struct {
	totalRows   uint64
	ref         changeRef
	base, patch []byte
}

// A patch contains strictly ordered byte offsets and the corresponding full
// rows. There is at most one patch per base, never a chain to replay.
func (p changePage) valid() bool {
	if len(p.patch) == 0 || len(p.patch)%changePatchRow != 0 || len(p.patch) > len(p.base)/8 {
		return false
	}
	var next uint32
	for data := p.patch; len(data) > 0; data = data[changePatchRow:] {
		off := binary.LittleEndian.Uint32(data)
		if off < next || off%changeRowBytes != 0 || off > uint32(len(p.base)-changeRowBytes) {
			return false
		}
		next = off + changeRowBytes
	}
	return true
}

func (p changePage) apply() {
	for data := p.patch; len(data) > 0; data = data[changePatchRow:] {
		off := binary.LittleEndian.Uint32(data)
		copy(p.base[off:], data[4:changePatchRow])
	}
}

// A dense edit, page resize or shift is cheaper to compact into a fresh base.
// Compare against the original base even after several incremental updates.
func changePatch(base, current []byte) ([]byte, bool) {
	if len(base) != len(current) {
		return nil, false
	}
	if bytes.Equal(base, current) {
		return nil, true
	}
	var patch []byte
	for i := 0; i < len(base); i += changeRowBytes {
		if bytes.Equal(base[i:i+changeRowBytes], current[i:i+changeRowBytes]) {
			continue
		}
		if len(patch)+changePatchRow > len(base)/8 {
			return nil, false
		}
		patch = binary.LittleEndian.AppendUint32(patch, uint32(i))
		patch = append(patch, current[i:i+changeRowBytes]...)
	}
	return patch, true
}

// Read one authenticated value and release the cursor before a potential
// write. The low-numbered parts are the old base rows, negative parts hold
// optional patches. The caller verifies the exact row count before updating.
func (b *writer) changePart(ctx context.Context, tx *sql.Tx, key string, part int, domain string) ([]byte, error) {
	rows, err := tx.QueryContext(ctx, "SELECT data FROM change_pages WHERE job=? AND part=?", key, part)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, errChangeInvalid
	}
	var raw sql.RawBytes
	if err := rows.Scan(&raw); err != nil {
		return nil, err
	}
	data, err := b.v.Open(domain, raw)
	if err != nil {
		return nil, errChangeInvalid
	}
	return data, rows.Close()
}

func (b *writer) readChangePages(ctx context.Context, tx *sql.Tx, key string, record []byte, visit func(int, changePage) error) error {
	var size uint64
	var legacy changeToken
	var refs []byte
	switch {
	case len(record) == len(changeHeader)+32+8 && bytes.HasPrefix(record, []byte(changeHeader)):
		if _, err := hex.Decode(legacy[:], record[len(changeHeader):len(record)-8]); err != nil {
			return errChangeInvalid
		}
		size = binary.LittleEndian.Uint64(record[len(record)-8:])
	case len(record) >= len(changeHeaderV2)+8 && bytes.HasPrefix(record, []byte(changeHeaderV2)):
		size = binary.LittleEndian.Uint64(record[len(changeHeaderV2):])
		refs = record[len(changeHeaderV2)+8:]
		if len(refs)%changeRefBytes != 0 || uint64(len(refs)/changeRefBytes) != 1+(size-1)/changePageSize {
			return errChangeInvalid
		}
	default:
		return errChangeInvalid
	}
	if size <= changePageSize || size%changeRowBytes != 0 {
		return errChangeInvalid
	}
	expected := 1 + (size-1)/changePageSize
	for pos := 0; pos < len(refs); pos += changeRefBytes {
		if changeToken(refs[pos+16:]) != (changeToken{}) {
			expected++
		}
	}
	var count uint64
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM change_pages WHERE job=?", key).Scan(&count); err != nil {
		return err
	}
	if count != expected {
		return errChangeInvalid
	}
	totalRows := size / changeRowBytes
	for i := 0; size > 0; i++ {
		ref := changeRef{base: legacy}
		if refs != nil {
			ref = changeRef{base: changeToken(refs), patch: changeToken(refs[16:])}
			refs = refs[changeRefBytes:]
		}
		base, err := b.changePart(ctx, tx, key, i, changeDomain(key, ref.base.id(), i))
		if err != nil {
			return err
		}
		if uint64(len(base)) != min(size, uint64(changePageSize)) {
			return errChangeInvalid
		}
		page := changePage{ref: ref, base: base, totalRows: totalRows}
		if ref.patch != (changeToken{}) {
			page.patch, err = b.changePart(ctx, tx, key, -1-i, ref.patchDomain(key, i))
			if err != nil {
				return err
			}
			if !page.valid() {
				return errChangeInvalid
			}
		}
		if err := visit(i, page); err != nil {
			return err
		}
		size -= uint64(len(base))
	}
	return nil
}

// Validate every old part under the final writer lock. Reuse an unchanged
// authenticated page or write an independently authenticated replacement.
// The header binds each generation to its job and position. Never write a
// new value under a retained generation, to prevent replay of a stale part.
func (b *writer) updateChangePages(tx *sql.Tx) ([]byte, error) {
	x := b.changes
	var raw []byte
	err := tx.QueryRowContext(b.ctx, "SELECT data FROM change_index WHERE id=?", x.key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errChangeInvalid
	}
	if err != nil {
		return nil, err
	}
	header, err := b.v.Open("changes/"+x.key, raw)
	if err != nil || !bytes.Equal(header, x.pageHeader) {
		return nil, errChangeInvalid
	}

	var fresh changeToken
	if _, err := rand.Read(fresh[:]); err != nil {
		return nil, err
	}
	if fresh == (changeToken{}) {
		return nil, errors.New("invalid change generation")
	}
	pages := append(x.pages, x.rows)
	record := binary.LittleEndian.AppendUint64([]byte(changeHeaderV2), uint64(len(x.pages))*changePageSize+uint64(len(x.rows)))
	store := func(i int, domain string, data []byte) error {
		value, err := b.v.Seal(domain, data)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(b.ctx, "INSERT OR REPLACE INTO change_pages(job,part,data) VALUES(?,?,?)", x.key, i, value)
		return err
	}
	changed := false
	next := 0
	visit := func(i int, old changePage) error {
		next = i + 1
		if i >= len(pages) {
			changed = true
			_, err := tx.ExecContext(b.ctx, "DELETE FROM change_pages WHERE job=? AND part IN (?,?)", x.key, i, -1-i)
			return err
		}
		ref := old.ref
		patch, sparse := changePatch(old.base, pages[i])
		switch {
		case !sparse:
			changed = true
			ref = changeRef{base: fresh}
			if err := store(i, changeDomain(x.key, fresh.id(), i), pages[i]); err != nil {
				return err
			}
		case !bytes.Equal(patch, old.patch):
			changed = true
			ref.patch = changeToken{}
			if len(patch) != 0 {
				ref.patch = fresh
				if err := store(-1-i, ref.patchDomain(x.key, i), patch); err != nil {
					return err
				}
			}
		}
		if ref.patch == (changeToken{}) && old.ref.patch != (changeToken{}) {
			if _, err := tx.ExecContext(b.ctx, "DELETE FROM change_pages WHERE job=? AND part=?", x.key, -1-i); err != nil {
				return err
			}
		}
		record = append(record, ref.base[:]...)
		record = append(record, ref.patch[:]...)
		return nil
	}
	if err := b.readChangePages(b.ctx, tx, x.key, header, visit); err != nil {
		return nil, err
	}
	// visit advances next for both existing and newly appended pages.
	for next < len(pages) {
		if err := visit(next, changePage{}); err != nil {
			return nil, err
		}
	}
	if !changed {
		return nil, nil
	}
	return record, nil
}
