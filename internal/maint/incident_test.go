package maint

import (
	"sovrel.local/sovrel/internal/model"
	"testing"
)

func TestIncidentReview(t *testing.T) {
	r := setup(t)
	ctx := t.Context()
	r.chunks(t, "survivor")
	file := []model.Entry{r.file("a", "survivor")}
	old := r.snapshot(t, "host", "job", 2, file)
	keep := r.snapshot(t, "host", "job", 1, file)
	verify := func() error { return Verify(ctx, r.s, r.v, r.dir, 30, true) }
	if err := verify(); err != nil {
		t.Fatal(err)
	}
	remove := func(id string) {
		for _, prefix := range []string{"commits/", "snapshots/"} {
			if e := r.s.Delete(ctx, prefix+id); e != nil {
				t.Fatal(e)
			}
		}
	}
	remove(old)
	if verify() == nil {
		t.Fatal("missing history ignored")
	}
	sampled := 0
	attempt := func(token string) (Incident, error) {
		return Reconcile(ctx, r.s, r.v, r.dir, 30, 2, token, nil, func(r RestoreTestResult) {
			if !r.Skipped {
				sampled++
			}
		})
	}
	plan, e := attempt("")
	if e != nil || len(plan.Missing) != 1 || plan.Missing[0] != old || plan.Token == "" || sampled != 0 {
		t.Fatal(plan, e)
	}
	if _, e = attempt("yes"); e == nil {
		t.Fatal("accepted wrong token")
	}
	r.snapshot(t, "host", "job", 0, file)
	if _, e = attempt(plan.Token); e == nil {
		t.Fatal("accepted stale token")
	}
	plan, e = attempt("")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = attempt(plan.Token); e != nil || sampled != 1 {
		t.Fatal(sampled, e)
	}
	if e = verify(); e != nil {
		t.Fatal(e)
	}
	if _, e := r.s.Get(ctx, "expired/"+old); e == nil {
		t.Fatal("false expiration")
	}
	if _, e := r.s.Get(ctx, "health/reconciliations/"+plan.Token); e != nil {
		t.Fatal(e)
	}
	remove(keep)
	if verify() == nil {
		t.Fatal("later loss masked")
	}
	if _, e = attempt(plan.Token); e == nil {
		t.Fatal("accepted replay")
	}
}

func TestReconciliationFailsClosed(t *testing.T) {
	for _, failure := range []string{"corrupt-receipt", "missing-pack", "no-survivor", "no-sample"} {
		t.Run(failure, func(t *testing.T) {
			r := setup(t)
			ctx := t.Context()
			pack := r.chunks(t, "content")
			files := []model.Entry{r.file("a", "content")}
			old := r.snapshot(t, "host", "job", 2, files)
			if failure != "no-survivor" {
				if failure == "no-sample" {
					files = nil
				}
				r.snapshot(t, "host", "job", 1, files)
			}
			verify := func() error { return Verify(ctx, r.s, r.v, r.dir, 30, true) }
			if e := verify(); e != nil {
				t.Fatal(e)
			}
			for _, prefix := range []string{"commits/", "snapshots/"} {
				if e := r.s.Delete(ctx, prefix+old); e != nil {
					t.Fatal(e)
				}
			}
			if verify() == nil {
				t.Fatal("missing history ignored")
			}
			plan, e := Reconcile(ctx, r.s, r.v, r.dir, 30, 2, "", nil, nil)
			if failure == "no-survivor" {
				if e == nil {
					t.Fatal("accepted empty inventory")
				}
			} else {
				if e != nil {
					t.Fatal(e)
				}
				if failure == "corrupt-receipt" {
					if e = r.s.PutNew(ctx, "health/reconciliations/"+plan.Token, []byte("damaged")); e != nil {
						t.Fatal(e)
					}
				}
				if failure == "missing-pack" {
					if e = r.s.Delete(ctx, "packs/"+pack); e != nil {
						t.Fatal(e)
					}
				}
				if _, e = Reconcile(ctx, r.s, r.v, r.dir, 30, 2, plan.Token, nil, nil); e == nil {
					t.Fatal("cleared incident")
				}
			}
			state, e := loadCycle(r.dir, r.v)
			if e != nil || !state.Committed[old] {
				t.Fatal("lost ledger", e)
			}
			if bad, e := latched(ctx, r.s); e != nil || !bad {
				t.Fatal("lost health latch", e)
			}
		})
	}
}
