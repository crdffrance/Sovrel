package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
	"sovrel.local/sovrel/internal/model"
)

// Search is read-only. Keep each plan separate, cap output per plan and
// report unavailable plans even when another plan returned matching files.
func runSearch(ctx context.Context, base string, selected Plan, args []string, out io.Writer) error {
	if len(args) < 1 || len(args) > 2 || len(args) == 2 && args[1] != "--all-plans" || strings.TrimSpace(args[0]) == "" {
		return errors.New("use search TEXT [--all-plans]")
	}
	plans := []Plan{selected}
	if len(args) == 2 {
		var err error
		plans, err = ListPlans(base)
		if err != nil {
			return err
		}
		if len(plans) == 0 {
			return errors.New("no backup plans are configured")
		}
	}
	encoder := json.NewEncoder(out)
	var failures []error
	for _, plan := range plans {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		hits, err := searchPlan(ctx, base, plan, args[0], 251)
		if err != nil {
			failures = append(failures, fmt.Errorf("plan %s: %w", plan.Name, err))
			continue
		}
		if len(hits) > 250 {
			hits = hits[:250]
			failures = append(failures, fmt.Errorf("plan %s: showing the first 250 hits, narrow the search", plan.Name))
		}
		for _, hit := range hits {
			if err := encoder.Encode(struct {
				Plan, Snapshot, Job, Path string
				Created                   time.Time
				Size                      int64
			}{plan.Name, hit.Snapshot.ID, hit.Snapshot.Job, hit.Path, hit.Snapshot.Created, hit.Size}); err != nil {
				return err
			}
		}
	}
	return errors.Join(failures...)
}

// SearchAllPlans keeps a bounded set of the newest matches and still reports
// unreachable plans. A result always carries the source plan for selection.
func SearchAllPlans(ctx context.Context, base, needle string) ([]RestoreSearchResult, error) {
	plans, err := ListPlans(base)
	if err != nil {
		return nil, err
	}
	var hits []RestoreSearchResult
	var failures []error
	for _, plan := range plans {
		if ctx.Err() != nil {
			return hits, errors.Join(append(failures, ctx.Err())...)
		}
		found, e := searchPlan(ctx, base, plan, needle, 250)
		if e != nil {
			failures = append(failures, fmt.Errorf("plan %s: %w", plan.Name, e))
			continue
		}
		for i := range found {
			found[i].Plan = plan.Name
		}
		hits = append(hits, found...)
		slices.SortStableFunc(hits, func(a, b RestoreSearchResult) int { return b.Snapshot.Created.Compare(a.Snapshot.Created) })
		if len(hits) > 250 {
			clear(hits[250:])
			hits = hits[:250]
		}
	}
	return hits, errors.Join(failures...)
}

// AppKit may decompose accents in file URLs. This comparison key is used
// only for Finder lookups. Each result retains its exact authenticated path.
func fileManagerSpelling(name string) string {
	if runtime.GOOS == "darwin" {
		return norm.NFC.String(name)
	}
	return name
}

// VersionsForSource resolves file-manager input against configured roots.
// Never open, execute or write to the path supplied by another application.
func VersionsForSource(ctx context.Context, base, input string) ([]RestoreSearchResult, error) {
	if !filepath.IsAbs(input) || filepath.Clean(input) != input || strings.ContainsAny(input, "\r\n\x00") {
		return nil, errors.New("choose an absolute file path")
	}
	plans, err := ListPlans(base)
	if err != nil {
		return nil, err
	}
	var hits []RestoreSearchResult
	var failures []error
	input = fileManagerSpelling(input)
	for _, p := range plans {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := validatePrivilegedOperationConfig(base, p.Config, "search", nil); err != nil {
			failures = append(failures, err)
			continue
		}
		c, e := readConfig(p.Config)
		if e == nil {
			e = validateRootOperationState(c)
		}
		if e != nil {
			failures = append(failures, e)
			continue
		}
		for _, job := range c.Jobs {
			// Only the matching copy of the roots is normalized. Never use
			// these paths to open either the source or the repository.
			job.Roots = slices.Clone(job.Roots)
			for i := range job.Roots {
				job.Roots[i].Path = fileManagerSpelling(job.Roots[i].Path)
			}
			path, _, e := resolveRestorePath(Config{Jobs: []model.Job{job}}, input, job.Name)
			if e != nil {
				continue
			}
			scope := model.Snapshot{Host: c.Host, Job: job.Name}
			key := fileManagerSpelling(path)
			found, e := (DesktopHistory{ConfigPath: p.Config}).searchFiles(ctx, 250, &scope, func(name string) bool { return fileManagerSpelling(name) == key })
			if e != nil {
				failures = append(failures, e)
				continue
			}
			for i := range found {
				found[i].Plan = p.Name
			}
			hits = append(hits, found...)
			slices.SortStableFunc(hits, func(a, b RestoreSearchResult) int { return b.Snapshot.Created.Compare(a.Snapshot.Created) })
			if len(hits) > 250 {
				clear(hits[250:])
				hits = hits[:250]
			}
		}
	}
	return hits, errors.Join(failures...)
}

func searchPlan(ctx context.Context, base string, plan Plan, needle string, limit int) ([]RestoreSearchResult, error) {
	if err := validatePrivilegedOperationConfig(base, plan.Config, "search", nil); err != nil {
		return nil, err
	}
	c, err := readConfig(plan.Config)
	if err != nil {
		return nil, err
	}
	if err = validateRootOperationState(c); err != nil {
		return nil, err
	}
	op, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	op, observer := startCLIReport(op, base, plan.Config, c, "search", nil, newRunLog(io.Discard))
	hits, err := (DesktopHistory{ConfigPath: plan.Config}).SearchRestoreFiles(op, needle, limit)
	if observer != nil {
		observer.finish(err)
	}
	return hits, err
}
