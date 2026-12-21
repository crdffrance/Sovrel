package app

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
)

func delegatedJobName(dir string) string { return "console-" + fleet.Hash([]byte(dir))[:24] }

// Reconstruct the names used when the policy was applied even if the source
// disk is gone. This catalog is for lookup only, never for opening sources.
func restoreCatalog(path string, c Config) []model.Job {
	m, err := managed(path, c)
	if err != nil || len(m.Active.Folders) == 0 {
		return c.Jobs
	}
	jobs := slices.Clone(c.Jobs)
	for _, folder := range m.Active.Folders {
		alias, rel, ok := strings.Cut(folder, "/")
		root, exists := m.Roots[alias]
		if !ok || !exists || m.IDs[folder] == "" || !filepath.IsAbs(root.Path) || rel == "." || !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\:\x00\r\n") || !filepath.IsLocal(filepath.FromSlash(rel)) {
			continue
		}
		dir := filepath.Join(root.Path, filepath.FromSlash(rel))
		name := delegatedJobName(dir)
		jobs = append(jobs, model.Job{Name: name, Alias: name, Path: dir, Roots: []model.Root{{Name: name, Path: dir}}})
	}
	return jobs
}

// Keep only display fields of matching rows. Never retain entire manifest
// pages or stream to a potentially closed pipe while the repository is locked.
type archiveRow struct {
	kind, path string
	size       int64
}

type archiveListing struct {
	dir       string
	recursive bool
	found     bool
	rows      []archiveRow
}

func (l *archiveListing) page(entries []model.Entry) error {
	prefix := ""
	if l.dir != "" {
		if !fs.ValidPath(l.dir) || l.dir == "." {
			return fmt.Errorf("invalid archive directory %q", l.dir)
		}
		prefix = l.dir + "/"
	}
	for i := range entries {
		e := &entries[i]
		if l.dir != "" && e.Path == l.dir {
			if e.Kind != "dir" {
				return fmt.Errorf("%q is not a directory", l.dir)
			}
			l.found = true
		}
		rel, ok := strings.CutPrefix(e.Path, prefix)
		if ok && rel != "" && (l.recursive || !strings.Contains(rel, "/")) {
			l.rows = append(l.rows, archiveRow{e.Kind, e.Path, e.Size})
		}
	}
	return nil
}

func (l *archiveListing) print(out io.Writer, snap model.Snapshot) error {
	if l.dir != "" && !l.found {
		return fmt.Errorf("directory %q not found in snapshot %s", l.dir, snap.ID)
	}
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "Snapshot %s  %q  %s\n", snap.ID, snap.Job, snap.Created.Local().Format("2006-01-02 15:04:05 MST"))
	if n := snap.OmittedEntries(); n > 0 {
		fmt.Fprintf(w, "WARNING: partial backup (%d skipped entries)\n", n)
	}
	fmt.Fprintln(w, "TYPE\tBYTES\tARCHIVE PATH")
	for _, entry := range l.rows {
		fmt.Fprintf(w, "%s\t%d\t%q\n", entry.kind, entry.size, entry.path)
	}
	return w.Flush()
}
