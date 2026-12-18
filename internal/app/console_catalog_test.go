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
	names := displaySources(l, []model.Job{{Path: filepath.Join("private", "Fotos")}, {Database: &model.Database{Name: "sales", DefaultsFile: "secret"}}})
	if len(names) != 2 || names["a"].Names[0] != "Fotos" || names["b"].Names[0] != "sales" {
		t.Fatal(names)
	}
	report := fleet.Report{Plans: []fleet.Status{{SourceNames: names}}}
	if !stripSourceMetadata(&report) || stripSourceMetadata(&report) || report.Plans[0].SourceNames != nil {
		t.Fatal("fallback")
	}
}
