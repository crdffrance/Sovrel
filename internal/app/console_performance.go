package app

import (
	"slices"
	"sovrel.local/sovrel/internal/fleet"
)

// Strip only new, optional telemetry on strict older consoles. Reports can
// share slices and run pointers with the daemon. Never edit them in place.
func stripPerformance(report *fleet.Report) bool {
	changed := false
	if report.Update != nil && report.Update.Cause != "" {
		u := *report.Update
		u.Cause = ""
		report.Update = &u
		changed = true
	}
	trim := func(run *fleet.Run) *fleet.Run {
		if run == nil || run.Metrics == nil {
			return run
		}
		cp := *run
		cp.Metrics = nil
		changed = true
		return &cp
	}
	plans := slices.Clone(report.Plans)
	for i := range plans {
		p := &plans[i]
		if p.Inventory != nil && (p.Inventory.ConfiguredCipher != "" || p.Inventory.Deferred) {
			inv := *p.Inventory
			inv.ConfiguredCipher = ""
			inv.Deferred = false
			p.Inventory = &inv
			changed = true
		}
		if p.Live != nil && p.Live.Ops != nil {
			l := *p.Live
			o := *l.Ops
			o.Run = trim(o.Run)
			if o.FileMetrics != nil && o.FileMetrics.S3IndexMS != 0 {
				m := *o.FileMetrics
				m.S3IndexMS = 0
				o.FileMetrics = &m
				changed = true
			}
			l.Ops = &o
			p.Live = &l
		}
		cloned := false
		for j, e := range p.Events {
			if e.Trace != nil && e.Trace.Metrics != nil {
				if !cloned {
					p.Events = slices.Clone(p.Events)
					cloned = true
				}
				p.Events[j].Trace = trim(e.Trace)
			}
		}
	}
	if changed {
		report.Plans = plans
	}
	return changed
}
