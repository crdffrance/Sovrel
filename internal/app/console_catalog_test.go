package app

import (
	"io"
	"path/filepath"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
	"testing"
	"time"
)

func TestCatalogConsent(t *testing.T) {
	base := filepath.Join(t.TempDir(), "config")
	a := connection{ID: "test"}
	for _, v := range []struct {
		action string
		on     bool
	}{{"all", false}, {"explore", true}, {"all", true}} {
		if err := controlCommand(base, a, []string{v.action, "on"}, io.Discard); err != nil {
			t.Fatal(err)
		}
		if (catalogGrant(base, a) != "") != v.on {
			t.Fatal("consent mismatch")
		}
	}
	grant := catalogGrant(base, a)
	catalogWorker.Lock()
	catalogWorker.query = fleet.Inquiry{Agent: a.ID, Grant: grant, Binding: "bind", Plan: "default", Expires: time.Now().Add(time.Minute)}
	catalogWorker.page = &fleet.CatalogPage{Nonce: "a"}
	catalogWorker.Unlock()
	defer func() {
		catalogWorker.Lock()
		catalogWorker.query = fleet.Inquiry{}
		catalogWorker.page = nil
		catalogWorker.Unlock()
	}()
	report := fleet.Report{Plans: []fleet.Status{{Name: "default", Live: &fleet.LiveStatus{Binding: "bind"}}}}
	advertiseCatalog(base, a, &report)
	if report.Page == nil {
		t.Fatal("missing authorized page")
	}
	for _, control := range []string{"explore", "all"} {
		if err := controlCommand(base, a, []string{control, "off"}, io.Discard); err != nil {
			t.Fatal(err)
		}
		report.Page = nil
		report.Explore = ""
		advertiseCatalog(base, a, &report)
		if report.Page != nil || report.Explore != "" {
			t.Fatal("stale authorization")
		}
	}
}

func TestSourceMetadataBoundary(t *testing.T) {
	l := &fleet.LiveStatus{Jobs: []fleet.JobInfo{{ID: "a"}, {ID: "b"}}}
	names := displaySources(l, []model.Job{{Path: filepath.Join("private", "Fotos")}, {Database: &model.Database{Name: "sales", DefaultsFile: "secret"}}}, localControls{Names: true})
	if len(names) != 2 || names["a"].Names[0] != "Fotos" || names["b"].Names[0] != "sales" {
		t.Fatal(names)
	}
	report := fleet.Report{Plans: []fleet.Status{{SourceNames: names}}}
	if !stripSourceMetadata(&report) || stripSourceMetadata(&report) || report.Plans[0].SourceNames != nil {
		t.Fatal("fallback")
	}
}

func TestFullSourceDetails(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config")
	a := connection{ID: "test"}
	first, second := filepath.Join(dir, "a", "site"), filepath.Join(dir, "b", "site")
	jobs := []model.Job{
		{Roots: []model.Root{{Path: first}, {Path: second}}},
		{Database: &model.Database{Engine: "mariadb", Name: "threatcenter", Table: "events_1", DefaultsFile: "secret", PGHost: "private"}},
		{Capture: &model.Capture{Kind: "custom", Source: "secret"}},
	}
	l := &fleet.LiveStatus{Jobs: []fleet.JobInfo{{ID: "a", Kind: "files"}, {ID: "b", Kind: "mariadb"}, {ID: "c", Kind: "capture"}}}
	grant := func(flag, value string) map[string]fleet.SourceSummary {
		t.Helper()
		if err := controlCommand(base, a, []string{flag, value}, io.Discard); err != nil {
			t.Fatal(err)
		}
		return displaySources(l, jobs, controls(base, a))
	}
	if v := grant("names", "on"); len(v["a"].Paths) > 0 || v["b"].Table != "" {
		t.Fatal("old permission expanded")
	}
	v := grant("names", "full")
	if len(v) != 2 || len(v["a"].Paths) != 2 || v["a"].Paths[0] != first || v["a"].Paths[1] != second || v["b"].Names[0] != "threatcenter" || v["b"].Table != "" {
		t.Fatal(v)
	}
	v = grant("tables", "on")
	if v["b"].Table != "events_1" {
		t.Fatal(v)
	}
	rep := fleet.Report{Explore: "grant", Plans: []fleet.Status{{SourceNames: v}}}
	if !stripSourceDetails(&rep) || stripSourceDetails(&rep) || rep.Explore != "grant" || len(v["a"].Paths) > 0 || len(v["a"].Names) != 2 || v["b"].Table != "" {
		t.Fatal("lossy legacy fallback")
	}
	if v = grant("all", "on"); len(v["a"].Paths) != 2 {
		t.Fatal("lost explicit permission")
	}
	if v = grant("names", "on"); len(v["a"].Paths) != 0 {
		t.Fatal("full paths still shared")
	}
	if v = grant("names", "off"); len(v) != 0 {
		t.Fatal("revocation ignored")
	}
	a.ObserveOnly = true
	if err := controlCommand(base, a, []string{"names", "full"}, io.Discard); err == nil {
		t.Fatal("granted in monitor mode")
	}
}
