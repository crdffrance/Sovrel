//go:build !windows

package main

import (
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
)

type folderTestApp struct {
	fyne.App
	opened string
}

func (a *folderTestApp) OpenURL(u *url.URL) error {
	a.opened = u.String()
	return nil
}

func TestRevealRestoredFolder(t *testing.T) {
	u := testDesktop(t)
	a := &folderTestApp{App: u.app}
	u.app = a
	dir := filepath.Join(t.TempDir(), "Résumé #2 % ?")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	u.openFolder(dir)
	got, err := url.Parse(a.opened)
	if err != nil || got.Scheme != "file" || got.Host != "" || got.Fragment != "" || got.RawQuery != "" || got.Path != dir {
		t.Fatalf("wrong folder URL %q (%v)", a.opened, err)
	}
	a.opened = ""
	file := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(file, []byte("note"), 0600); err != nil {
		t.Fatal(err)
	}
	u.openFolder(file)
	if a.opened != "" {
		t.Fatal("opened a file instead of a folder")
	}
}
