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

func printArchive(out io.Writer, snap model.Snapshot, dir string, recursive bool) error {
	prefix := ""
	if dir != "" {
		if !fs.ValidPath(dir) || dir == "." {
			return fmt.Errorf("invalid archive directory %q", dir)
		}
		found := false
		for _, entry := range snap.Entries {
			if entry.Path == dir {
				if entry.Kind != "dir" {
					return fmt.Errorf("%q is not a directory", dir)
				}
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("directory %q not found in snapshot %s", dir, snap.ID)
		}
		prefix = dir + "/"
	}
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "Snapshot %s  %q  %s\n", snap.ID, snap.Job, snap.Created.Local().Format("2006-01-02 15:04:05 MST"))
	if n := snap.OmittedEntries(); n > 0 {
		fmt.Fprintf(w, "WARNING: partial backup (%d skipped entries)\n", n)
	}
	fmt.Fprintln(w, "TYPE\tBYTES\tARCHIVE PATH")
	for _, entry := range snap.Entries {
		rel, ok := strings.CutPrefix(entry.Path, prefix)
		if !ok || rel == "" || (!recursive && strings.Contains(rel, "/")) {
			continue
		}
		fmt.Fprintf(w, "%s\t%d\t%q\n", entry.Kind, entry.Size, entry.Path)
	}
	return w.Flush()
}
