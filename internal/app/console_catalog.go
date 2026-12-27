package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/sqlbackup"
)

// A single short-lived, read-only request may run between heartbeats.
// The page is never persisted. Recheck the local grant before returning it.
var catalogWorker struct {
	sync.Mutex
	busy  bool
	query fleet.Inquiry
	page  *fleet.CatalogPage
}

func catalogGrant(base string, a connection) string {
	g := controls(base, a)
	if a.ObserveOnly || g.Explore == "" {
		return ""
	}
	return fleet.Hash([]byte(g.Explore))
}
func advertiseCatalog(base string, a connection, r *fleet.Report) {
	grant := catalogGrant(base, a)
	if grant == "" {
		return
	}
	r.Explore = grant
	catalogWorker.Lock()
	q, page := catalogWorker.query, catalogWorker.page
	catalogWorker.Unlock()
	if page != nil && q.Agent == a.ID && q.Grant == grant && q.Expires.After(time.Now()) {
		for _, p := range r.Plans {
			if p.Name == q.Plan && p.Live != nil && p.Live.Binding == q.Binding {
				r.Page = page
			}
		}
	}
	if raw, err := json.Marshal(r); err != nil || len(raw) > 1<<20 {
		r.Page = nil
		r.Explore = ""
	}
}
func queueCatalog(ctx context.Context, base string, a connection, signed fleet.Signed) {
	q, err := signed.Inquiry(a.Signer, a.ID, catalogGrant(base, a), time.Now())
	if err != nil || !slices.Contains(a.Plans, q.Plan) {
		return
	}
	catalogWorker.Lock()
	defer catalogWorker.Unlock()
	if catalogWorker.busy || catalogWorker.query.Nonce == q.Nonce {
		return
	}
	catalogWorker.busy = true
	catalogWorker.query = q
	catalogWorker.page = nil
	go func() {
		ctx, cancel := context.WithDeadline(ctx, q.Expires)
		defer cancel()
		page := fleet.CatalogPage{Nonce: q.Nonce}
		if err := readCatalog(ctx, base, a, q, &page); err != nil {
			page = fleet.CatalogPage{Nonce: q.Nonce, Failed: true}
		}
		catalogWorker.Lock()
		catalogWorker.page = &page
		catalogWorker.busy = false
		catalogWorker.Unlock()
		time.AfterFunc(time.Until(q.Expires), func() {
			catalogWorker.Lock()
			defer catalogWorker.Unlock()
			if catalogWorker.query.Nonce == q.Nonce {
				catalogWorker.page = nil
			}
		})
	}()
}
func readCatalog(ctx context.Context, base string, a connection, q fleet.Inquiry, out *fleet.CatalogPage) error {
	path, err := PlanConfigPath(base, q.Plan)
	if err != nil || checkSystemAgentPlanAccess(base, path) != nil {
		return errPolicy
	}
	c, err := readConfig(path)
	if err != nil {
		return err
	}
	m, err := managed(path, c)
	if err != nil || m.Agent != a.ID || m.Plan != q.Plan {
		return errPolicy
	}
	live := catalog(base, q.Plan, c, a)
	if live == nil || live.Binding != q.Binding {
		return errPolicy
	}
	add := func(name, kind string, size int64) bool {
		if !fleet.CatalogName(name) {
			return true
		}
		if q.Offset > 0 {
			q.Offset--
			return true
		}
		if len(out.Items) == fleet.ExplorePage {
			out.More = true
			return false
		}
		out.Items = append(out.Items, fleet.CatalogItem{Name: name, Kind: kind, Size: size})
		return true
	}
	switch q.Kind {
	case "folders":
		anchor, ok := m.Roots[q.Root]
		if !ok {
			return errPolicy
		}
		verified, e := checkedTree(path, c, anchor.Path, anchor.ID)
		if e != nil || verified != anchor {
			return errPolicy
		}
		sub := "."
		if q.Path != "" {
			if _, _, e = m.sources(path, c, []string{q.Root + "/" + q.Path}, nil); e != nil {
				return e
			}
			sub = filepath.FromSlash(q.Path)
		}
		root, e := os.OpenRoot(anchor.Path)
		if e != nil {
			return e
		}
		defer root.Close()
		d, e := root.Open(sub)
		if e != nil {
			return e
		}
		defer d.Close()
		before, e := d.Stat()
		if e != nil || !before.IsDir() {
			return errPolicy
		}
		if q.Path != "" {
			if _, _, e = m.sources(path, c, []string{q.Root + "/" + q.Path}, nil); e != nil {
				return e
			}
		}
		st, e := os.Lstat(filepath.Join(anchor.Path, sub))
		if e != nil || !os.SameFile(before, st) {
			return errPolicy
		}
		prefix := q.Root + "/"
		if q.Path != "" {
			prefix += q.Path + "/"
		}
		for ctx.Err() == nil {
			list, e := d.ReadDir(128)
			for _, f := range list {
				if !f.IsDir() || !fleet.CatalogName(f.Name()) {
					continue
				}
				if _, _, err = m.sources(path, c, []string{prefix + f.Name()}, nil); err == nil && !add(f.Name(), "dir", 0) {
					return nil
				}
			}
			if e == io.EOF {
				return nil
			}
			if e != nil {
				return e
			}
		}
		return ctx.Err()
	case "tables", "databases":
		names, e := sqlbackup.Discover(ctx, q.Engine)
		if e != nil {
			return e
		}
		if q.Kind == "tables" {
			if !slices.Contains(names, q.Database) {
				return errPolicy
			}
			names, e = sqlbackup.CatalogTables(ctx, q.Engine, q.Database)
			if e != nil {
				return e
			}
		}
		for _, n := range names {
			if !add(n, q.Kind, 0) {
				break
			}
		}
		return nil
	case "entries", "point", "omissions":
		idx := slices.IndexFunc(live.Jobs, func(j fleet.JobInfo) bool { return j.ID == q.Source })
		if idx < 0 {
			return errPolicy
		}
		s, v, cfg, close, e := (DesktopHistory{ConfigPath: path, readOnly: true}).open(ctx)
		if e != nil {
			return e
		}
		defer close()
		if binding(cfg) != binding(c) {
			return errPolicy
		}
		if q.Kind != "entries" {
			grant := controls(base, a)
			if q.Kind == "omissions" && !grant.Omissions {
				return errPolicy
			}
			snap, err := engine.ReadSnapshotHeader(ctx, s, v, q.Snapshot)
			if err != nil {
				return err
			}
			if snap.Host != c.Host || snap.Job != c.Jobs[idx].Name || snap.ID != q.Snapshot {
				return errPolicy
			}
			if q.Kind == "point" {
				return nil
			}
			return omittedPage(snap, out)
		}
		prefix := q.Path
		if prefix != "" {
			prefix += "/"
		}
		stop := errors.New("page complete")
		err = engine.VisitSourceEntries(ctx, s, v, q.Snapshot, c.Host, c.Jobs[idx].Name, func(entries []model.Entry) error {
			for _, entry := range entries {
				if name, ok := strings.CutPrefix(entry.Path, prefix); ok && !strings.Contains(name, "/") && !add(name, entry.Kind, entry.Size) {
					return stop
				}
			}
			return ctx.Err()
		})
		if err == stop {
			return nil
		}
		return err
	}
	return errPolicy
}

var labelPart = regexp.MustCompile("^[\\p{L}\\p{M}\\p{N} ._()-]+$")

// Only share configured source paths with explicit permission. No capture
// commands, DSNs or configuration fields are serialized as display labels.
func displaySources(l *fleet.LiveStatus, jobs []model.Job, grant localControls) map[string]fleet.SourceSummary {
	if !grant.Names || l == nil || len(l.Jobs) != len(jobs) {
		return nil
	}
	result := map[string]fleet.SourceSummary{}
	for i, j := range jobs {
		var summary fleet.SourceSummary
		add := func(s string) {
			summary.Total++
			if len(summary.Names) < 16 && fleet.CatalogName(s) && strings.TrimSpace(s) == s && strings.Trim(s, ".") != "" && labelPart.MatchString(s) {
				summary.Names = append(summary.Names, s)
			}
		}
		directory := func(path string) {
			path = filepath.Clean(path)
			add(filepath.Base(path))
			if grant.FullPaths && filepath.IsAbs(path) && len(summary.Paths) < 16 && fleet.ValidSourcePath(path) {
				summary.Paths = append(summary.Paths, path)
			}
		}
		if j.Database != nil {
			add(j.Database.Name)
			if grant.Tables && fleet.ValidTableName(j.Database.Table) {
				summary.Table = j.Database.Table
			}
		} else if j.Capture == nil {
			if len(j.Roots) == 0 && j.Path != "" {
				directory(j.Path)
			}
			for _, r := range j.Roots {
				directory(r.Path)
			}
		}
		if len(summary.Names) > 0 || len(summary.Paths) > 0 {
			result[l.Jobs[i].ID] = summary
		}
	}
	return result
}

// Retry on older consoles with basenames, preserving the exploration grant.
func stripSourceDetails(r *fleet.Report) bool {
	changed := false
	for _, p := range r.Plans {
		for id, item := range p.SourceNames {
			if len(item.Paths) == 0 && item.Table == "" {
				continue
			}
			changed = true
			item.Paths = nil
			item.Table = ""
			if len(item.Names) == 0 {
				delete(p.SourceNames, id)
			} else {
				p.SourceNames[id] = item
			}
		}
	}
	return changed
}
func stripSourceMetadata(r *fleet.Report) bool {
	found := false
	for i, p := range r.Plans {
		found = found || len(p.SourceNames) > 0
		r.Plans[i].SourceNames = nil
	}
	return found
}
func limitSourceMetadata(r *fleet.Report) {
	size := 0
	for _, p := range r.Plans {
		if len(p.SourceNames) > 0 {
			raw, _ := json.Marshal(p.SourceNames)
			size += len(raw)
		}
	}
	if size == 0 {
		return
	}
	raw, _ := json.Marshal(r)
	if size > 64<<10 || len(raw) > 1<<20 {
		if stripSourceDetails(r) {
			limitSourceMetadata(r)
			return
		}
		stripSourceMetadata(r)
	}
}

func omittedPage(snap model.Snapshot, out *fleet.CatalogPage) error {
	for _, group := range []struct {
		kind  string
		paths []string
	}{{"locked", snap.SkippedLockedPaths}, {"omitted", snap.SkippedSourcePaths}} {
		for _, name := range group.paths {
			if len(out.Items) == fleet.ExplorePage {
				break
			}
			if fleet.CatalogOmission(name) {
				out.Items = append(out.Items, fleet.CatalogItem{Name: name, Kind: group.kind})
			}
		}
	}
	out.More = int64(len(out.Items)) < snap.OmittedEntries()
	return nil
}
