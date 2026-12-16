package main

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func TestSingleRestorePath(t *testing.T) {
	dir := t.TempDir()
	for _, s := range []string{"", "..", ".", "../escape", "a/b", "a\\b", "a:b"} {
		if _, e := singleRestorePath(dir, s); e == nil {
			t.Fatal(s)
		}
	}
	if _, e := singleRestorePath(dir, "Résumé 🍀.docx"); e != nil {
		t.Fatal(e)
	}
}
func TestSafeOfficePreview(t *testing.T) {
	doc := func(name, xml string) string {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte(xml)); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		return string(officePreview(buf.Bytes()))
	}
	for _, name := range []string{"word/document.xml", "content.xml"} {
		if s := doc(name, "<doc><w:p>plan &amp; café</w:p></doc>"); s != "plan & café\n" {
			t.Fatal(s)
		}
		for _, x := range []string{"<p>bad", "<!DOCTYPE d><p>ignored</p>", strings.Repeat("<a>", 100), "<p>" + strings.Repeat("x", 2<<20) + "</p>"} {
			if doc(name, x) != "" {
				t.Fatal("bad XML accepted")
			}
		}
	}
	if doc("../content.xml", "<p>text</p>") != "" {
		t.Fatal("unexpected member read")
	}
}
