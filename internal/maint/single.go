package maint

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/space"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

type singleFileTarget struct {
	path, published string
	keepBoth        bool
}

// RestoreSingleFile never takes the output filename from an archive. Publish
// only after checking every chunk. Do not copy ACLs or executable permissions.
func RestoreSingleFile(ctx context.Context, s store.Store, v *vault.Vault, id, selection, dest, cache string, keepBoth bool, report func(RestoreProgress), workers int) (string, error) {
	file := singleFileTarget{path: dest, keepBoth: keepBoth}
	if !filepath.IsAbs(dest) || dest != filepath.Clean(dest) || !filepath.IsLocal(filepath.Base(dest)) || runtime.GOOS == "windows" && windowsFileComponent(filepath.Base(dest)) != filepath.Base(dest) {
		return "", errors.New("choose a clean absolute output file path")
	}
	err := restorePaths(ctx, s, v, id, []string{selection}, dest, cache, report, &file, workers)
	return file.published, err
}

func (target *singleFileTarget) publish(ctx context.Context, r *blockReader, e model.Entry, report func(RestoreProgress)) (err error) {
	dir, name := filepath.Split(target.path)
	root, err := openRestoreRootWithCreate(dir, false)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err = root.Lstat(name); err == nil && !target.keepBoth {
		return os.ErrExist
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = space.Check(dir, uint64(max(1, e.Size))); err != nil {
		return err
	}
	if err = checkRestorePublication(root, root.Link); err != nil {
		return err
	}
	tmp := ".sovrel-save-" + rand.Text()
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Remove(tmp)) }()
	defer out.Close()
	if err = privatefile.RestrictOpen(out, 0600); err != nil {
		return err
	}
	progress := startRestoreProgress(report, 1, e.Size)
	if err = r.writeFile(ctx, out, e, progress); err != nil {
		return err
	}
	if err = out.Sync(); err != nil {
		return err
	}
	info, err := out.Stat()
	if err != nil {
		return err
	}
	if info.Size() != e.Size {
		return errors.New("recovered file size mismatch")
	}
	if err = out.Close(); err != nil {
		return err
	}
	latest, err := root.Lstat(tmp)
	if err != nil || !os.SameFile(info, latest) {
		return errors.New("temporary recovery file changed")
	}
	policy := restoreNamePolicy{windows: runtime.GOOS == "windows"}
	for n := 0; n < 1000; n++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		candidate := name
		if n > 0 {
			candidate = policy.numberedCopy(name, n)
		}
		err = root.Link(tmp, candidate)
		if err == nil {
			target.published = filepath.Join(dir, candidate)
			progress.fileDone()
			progress.finish()
			return nil
		}
		if !target.keepBoth || !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return errors.New("could not find a free output name")
}

// Reserve space for the conflict suffix even when the original name fills
// an entire component. Keep conventional extensions and Unicode boundaries.
func (p restoreNamePolicy) numberedCopy(name string, n int) string {
	suffix := fmt.Sprintf(" (restored %d)", n)
	ext := filepath.Ext(name)
	extLen := len(ext)
	if p.windows {
		extLen = len(utf16.Encode([]rune(ext)))
	}
	budget := 255 - len(suffix)
	if ext == name || extLen > budget-utf8.UTFMax {
		// Treat a dotfile or an oversized extension as part of the stem.
		return p.limitComponent(name, budget) + suffix
	}
	stem := strings.TrimSuffix(name, ext)
	return p.limitComponent(stem, budget-extLen) + suffix + ext
}
