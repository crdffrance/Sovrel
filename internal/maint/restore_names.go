package maint

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

type restoreNamePolicy struct {
	windows, foldCase, normalize bool
}

func detectRestoreNamePolicy(root *os.Root) (policy restoreNamePolicy, err error) {
	if runtime.GOOS == "windows" {
		return restoreNamePolicy{windows: true, foldCase: true}, nil
	}
	// Probe the destination, since macOS and mounted filesystems can have
	// different case and normalization rules from the system default.
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return policy, err
	}
	prefix := ".sovrel-name-test-" + hex.EncodeToString(random[:])
	name := prefix + "-A-é"
	if err := root.Mkdir(name, 0700); err != nil {
		return policy, err
	}
	defer func() { err = errors.Join(err, root.Remove(name)) }()
	matches := func(alias string) (bool, error) {
		_, err := root.Lstat(alias)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	policy.foldCase, err = matches(prefix + "-a-é")
	if err != nil {
		return policy, err
	}
	policy.normalize, err = matches(prefix + "-A-e\u0301")
	return policy, err
}

func windowsFileComponent(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, ". ")
	device, _, _ := strings.Cut(strings.ToUpper(name), ".")
	device = strings.TrimRight(device, " ")
	switch device {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return "_" + name
	}
	if strings.HasPrefix(device, "COM") || strings.HasPrefix(device, "LPT") {
		switch device[3:] {
		case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return "_" + name
		}
	}
	if name == "" {
		return "_"
	}
	return name
}

func (p restoreNamePolicy) limitComponent(name string, limit int) string {
	for i, r := range name {
		if p.windows {
			limit--
			if r > 0xffff {
				limit--
			}
		} else {
			limit -= utf8.RuneLen(r)
		}
		if limit < 0 {
			return name[:i]
		}
	}
	return name
}

func planRestoreNames(root *os.Root, names []string, report func(RestoreProgress)) (map[string]string, error) {
	policy, err := detectRestoreNamePolicy(root)
	if err != nil {
		return nil, fmt.Errorf("check destination filename rules: %w", err)
	}
	// Exact-name destinations with ordinary components need no second
	// path map. Names and parents have already been validated for uniqueness.
	if !policy.windows && !policy.foldCase && !policy.normalize && exactRestoreNames(names) {
		return nil, nil
	}
	return mapRestoreNames(names, policy, report), nil
}

func exactRestoreNames(names []string) bool {
	for _, name := range names {
		if name == restoreMarker || strings.HasPrefix(name, restoreMarker+"/") {
			return false
		}
		if len(name) > 255 {
			for part := range strings.SplitSeq(name, "/") {
				if len(part) > 255 {
					return false
				}
			}
		}
	}
	return true
}

func restoreName(outputs map[string]string, name string) string {
	if outputs == nil {
		return name
	}
	return outputs[name]
}

func mapRestoreNames(names []string, policy restoreNamePolicy, report func(RestoreProgress)) map[string]string {
	result := make(map[string]string, len(names)+1)
	result["."] = "."
	used := make(map[string]bool, len(names))
	folder := cases.Fold()
	key := func(parent, name string) string {
		if policy.foldCase {
			name = folder.String(name)
		}
		if policy.normalize {
			name = norm.NFC.String(name)
		}
		return path.Join(parent, name)
	}
	used[key(".", restoreMarker)] = true
	var assign func(string) string
	assign = func(original string) string {
		if chosen, ok := result[original]; ok {
			return chosen
		}
		parent := assign(path.Dir(original))
		base := path.Base(original)
		candidate := base
		if policy.windows {
			candidate = windowsFileComponent(candidate)
		}
		if candidate != base || policy.limitComponent(candidate, 255) != candidate || used[key(parent, candidate)] {
			sum := sha256.Sum256([]byte(original))
			ext := path.Ext(candidate)
			if len(ext) > 16 || ext == candidate {
				ext = ""
			}
			stem := strings.TrimSuffix(candidate, ext)
			for attempt := 0; ; attempt++ {
				suffix := "~" + hex.EncodeToString(sum[:6])
				if attempt > 0 {
					suffix += fmt.Sprintf("-%d", attempt)
				}
				candidate = policy.limitComponent(stem, 255-len(suffix)-len(ext)) + suffix + ext
				if !used[key(parent, candidate)] {
					break
				}
			}
		}
		used[key(parent, candidate)] = true
		chosen := path.Join(parent, candidate)
		result[original] = chosen
		if candidate != base {
			restoreNotice(report, fmt.Sprintf("Restoring %q as %q to fit the destination's filename rules.", original, chosen))
		}
		return chosen
	}
	for _, name := range names {
		assign(name)
	}
	return result
}

// Rebase an internal relative symlink if a component was renamed. An external
// or unselected target keeps the original link text.
func restoredLinkTarget(original, target string, names map[string]string) string {
	if names == nil || path.IsAbs(target) {
		return target
	}
	parent := path.Dir(original)
	linked := path.Clean(path.Join(parent, target))
	destination, found := names[linked]
	if !found && runtime.GOOS == "windows" && filepath.IsLocal(target) {
		// Old Windows snapshots may contain native separators. Prefer
		// a literal archive name, since Unix permits backslashes in names.
		linked = path.Clean(path.Join(parent, filepath.ToSlash(target)))
		destination, found = names[linked]
	}
	if !found || destination == linked && names[parent] == parent {
		return target
	}
	rebased, err := filepath.Rel(names[parent], destination)
	if err != nil {
		return target
	}
	return filepath.ToSlash(rebased)
}

// Open the destination one component at a time. os.OpenRoot(dest) alone can
// follow a link in an ancestor before it obtains its protecting directory
// handle. A privileged restore must not be redirected to another directory
// by an account that can edit an ancestor of --to.
func openRestoreRoot(dest string) (*os.Root, error) {
	return openRestoreRootWithCreate(dest, true)
}

func openRestoreRootWithCreate(dest string, create bool) (*os.Root, error) {
	abs, err := filepath.Abs(dest)
	if err != nil {
		return nil, err
	}
	abs = filepath.Clean(abs)
	if runtime.GOOS == "darwin" {
		// macOS exposes these root-owned system aliases by default. Resolve
		// only their exact built-in targets; links anywhere else in --to remain
		// forbidden, including a link under a user's home directory.
		for _, alias := range []string{"/var", "/tmp", "/etc"} {
			if abs != alias && !strings.HasPrefix(abs, alias+string(filepath.Separator)) {
				continue
			}
			link, err := os.Readlink(alias)
			if err != nil || link != "private/"+strings.TrimPrefix(alias, "/") {
				return nil, fmt.Errorf("restore destination system alias %q changed", alias)
			}
			abs = filepath.Clean("/private" + abs)
			break
		}
	}
	anchor := filepath.VolumeName(abs) + string(filepath.Separator)
	rel, err := filepath.Rel(anchor, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("restore destination is outside its volume")
	}
	root, err := os.OpenRoot(anchor)
	if err != nil {
		return nil, err
	}
	if rel == "." {
		return root, nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		expected, statErr := root.Lstat(part)
		if create && errors.Is(statErr, os.ErrNotExist) {
			if err := root.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				root.Close()
				return nil, err
			}
			expected, statErr = root.Lstat(part)
		}
		if statErr != nil || !expected.IsDir() || expected.Mode()&os.ModeSymlink != 0 {
			root.Close()
			if statErr != nil {
				return nil, statErr
			}
			return nil, fmt.Errorf("restore destination ancestor %q is not a real directory", part)
		}
		next, openErr := root.OpenRoot(part)
		if openErr == nil {
			var actual os.FileInfo
			actual, openErr = next.Stat(".")
			if openErr == nil && !os.SameFile(expected, actual) {
				openErr = errors.New("restore destination changed while opening it")
			}
		}
		root.Close()
		if openErr != nil {
			if next != nil {
				next.Close()
			}
			return nil, openErr
		}
		root = next
	}
	return root, nil
}

// PartialRestoreError reports a completed file restore with missing links or metadata.
type PartialRestoreError struct{ OmittedLinks, OmittedMetadata int }

func (e PartialRestoreError) Error() string {
	msg := "Files restored."
	if e.OmittedLinks > 0 {
		msg += fmt.Sprintf(" Symbolic links omitted: %d.", e.OmittedLinks)
	}
	if e.OmittedMetadata > 0 {
		msg += fmt.Sprintf(" Extended metadata omitted for %d entries.", e.OmittedMetadata)
	}
	return msg
}
