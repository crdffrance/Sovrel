package maint

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"

	ds "github.com/bmatcuk/doublestar/v4"
)

type restoreFilterKey struct{}
type restoreFilter struct {
	include, exclude string
	preview          func(int, int64)
}

// WithRestorePatterns matches slash-separated archive paths, independently
// of literal selection. A non-nil preview stops after namespace validation.
// Return the exact marker key so "latest" can resume the same selection.
func WithRestorePatterns(ctx context.Context, include, exclude string, preview func(int, int64)) (context.Context, string, error) {
	for _, p := range []string{include, exclude} {
		if p != "" && (p == "." || !fs.ValidPath(p) || len(p) > 1024 || strings.ContainsAny(p, "\\\x00{}") || !ds.ValidatePattern(p)) {
			return ctx, "", errors.New("use a relative archive glob with / separators, without braces or relative traversal")
		}
	}
	f := restoreFilter{include, exclude, preview}
	return context.WithValue(ctx, restoreFilterKey{}, f), f.key(), nil
}

func (f restoreFilter) key() string {
	if f.include == "" && f.exclude == "" {
		return ""
	}
	data, _ := json.Marshal([2]string{f.include, f.exclude})
	return "\x00glob-v1:" + string(data)
}

func (f restoreFilter) matches(name string) bool {
	if f.include != "" && !ds.MatchUnvalidated(f.include, name) {
		return false
	}
	// A matched excluded directory prunes every descendant, even on legacy
	// unordered manifests. Including a directory alone does not select children.
	for f.exclude != "" {
		if ds.MatchUnvalidated(f.exclude, name) {
			return false
		}
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			break
		}
		name = name[:i]
	}
	return true
}
