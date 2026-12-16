package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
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
	return (DesktopHistory{ConfigPath: plan.Config}).SearchRestoreFiles(op, needle, limit)
}
