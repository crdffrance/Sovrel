package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
)

func TestDesktopLanguageSelectionAndTranslatedOptions(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	a.Settings().SetTheme(sovrelTheme{})
	preferences := a.Preferences()
	preferences.SetString(prefLanguage, "unsupported")
	if got := selectedDesktopLanguage(preferences).code; got != "en" {
		t.Fatalf("unexpected fallback language %q", got)
	}
	changed := false
	selector := desktopLanguageSelect(preferences, func() { changed = true })
	if len(selector.Options) != 10 || selector.Selected != "English" {
		t.Fatalf("unexpected language selector: %v, %q", selector.Options, selector.Selected)
	}
	selector.SetSelected("Français")
	if !changed || selectedDesktopLanguage(preferences).code != "fr" {
		t.Fatalf("French selection was not saved: %q", preferences.String(prefLanguage))
	}

	french, err := loadDesktopMessages("fr")
	if err != nil {
		t.Fatal(err)
	}
	previous := desktopMessages
	desktopMessages = french
	t.Cleanup(func() { desktopMessages = previous })
	var selected string
	options := newLocalizedSelect([]string{"Off", "Daily"}, func(key string) { selected = key })
	options.SetSelected("Off")
	if options.Selected != "Désactivé" || selected != "Off" || options.selectedKey() != "Off" {
		t.Fatalf("translated option changed its key: %q (%q)", options.Selected, selected)
	}
	u := newDesktopUI(a, a.NewWindow(productName))
	u.content()
	if u.tabs.Items[restoreView].Text != "Restaurer" {
		t.Fatalf("restore tab was not translated: %q", u.tabs.Items[restoreView].Text)
	}
}

// Include platform-specific files even when running on another OS. Comparing
// catalogs alone cannot catch a literal that was left out of every language.
func TestDesktopTranslationLiterals(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(files, "language.go") {
		t.Skip("standalone test executable without the desktop source tree")
	}
	catalog, err := loadDesktopMessages("fr")
	if err != nil {
		t.Fatal(err)
	}
	set := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := parser.ParseFile(set, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(source, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			fn, ok := call.Fun.(*ast.Ident)
			if !ok || fn.Name != "tr" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			key, err := strconv.Unquote(lit.Value)
			if err != nil || strings.TrimSpace(catalog[key]) == "" {
				t.Errorf("%s: missing translation for %q", set.Position(lit.Pos()), key)
			}
			return true
		})
	}
}

func TestDesktopLanguageCatalogs(t *testing.T) {
	// Keep the formatting arguments in the same order and the actual names
	// of files on disk intact. Check every catalog, including the reference.
	tokens := regexp.MustCompile(`%[dsqfv%]|private\.json|fingerprint\.txt`)
	french, err := loadDesktopMessages("fr")
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range desktopLanguages[1:] {
		t.Run(language.code, func(t *testing.T) {
			messages, err := loadDesktopMessages(language.code)
			if err != nil {
				t.Fatal(err)
			}
			for english, translated := range messages {
				if !slices.Equal(tokens.FindAllString(english, -1), tokens.FindAllString(translated, -1)) {
					t.Errorf("format arguments or recovery filenames changed for %q: %q", english, translated)
				}
			}
			for key := range french {
				if messages[key] == "" {
					t.Errorf("missing translation for %q", key)
				}
			}
			if messages["Settings"] == "Settings" {
				t.Error("settings label is still in English")
			}
			result := translateMessage(messages, "Verified %s", "21:45")
			if !strings.Contains(result, "21:45") || strings.Contains(result, "%!") {
				t.Errorf("date placeholder was lost in %q", result)
			}
		})
	}
}

func TestTranslatedScheduleRoundTrip(t *testing.T) {
	previous := desktopMessages
	defer func() { desktopMessages = previous }()
	for _, language := range desktopLanguages {
		catalog, err := loadDesktopMessages(language.code)
		if err != nil {
			t.Fatal(err)
		}
		desktopMessages = catalog
		for _, p := range schedulePresets {
			for _, age := range []bool{false, true} {
				label := scheduleLabel(p.value, age)
				if label == p.value || scheduleValue(label) != p.value {
					t.Errorf("%s preset %s -> %s -> %s", language.code, p.value, label, scheduleValue(label))
				}
				if language.code != "en" && (catalog[p.label] == "" || p.duration != "" && catalog[p.duration] == "") {
					t.Errorf("%s missing schedule preset %s", language.code, p.value)
				}
			}
		}
		if scheduleValue(" 3h45m ") != "3h45m" {
			t.Error("custom duration lost")
		}
	}
}

func TestDesktopCounts(t *testing.T) {
	previous := desktopMessages
	defer func() { desktopMessages = previous }()
	for _, language := range desktopLanguages {
		catalog, err := loadDesktopMessages(language.code)
		if err != nil {
			t.Fatal(err)
		}
		desktopMessages = catalog
		for _, noun := range []string{"file", "folder", "database", "source entry", "restore point", "locked item", "pack"} {
			if language.code == "en" {
				continue
			}
			plural := noun + "s"
			if noun == "source entry" {
				plural = "source entries"
			}
			forms := map[int64]string{1: noun, 2: plural, 5: plural}
			if language.code == "uk" || language.code == "pl" {
				forms[5] = noun + " (many)"
			}
			for n, key := range forms {
				if label := countLabel(n, noun); catalog[key] == "" || label != fmt.Sprintf("%d %s", n, catalog[key]) {
					t.Errorf("%s count fallback for %s: %q", language.code, key, label)
				}
			}
		}
		for n, want := range map[string]map[int64]string{
			"fr": {0: "0 fichier", 1: "1 fichier", 2: "2 fichiers"},
			"uk": {0: "0 файлів", 1: "1 файл", 2: "2 файли", 11: "11 файлів", 21: "21 файл", 25: "25 файлів", 111: "111 файлів"},
			"pl": {0: "0 plików", 1: "1 plik", 12: "12 plików", 21: "21 plików", 22: "22 pliki", 113: "113 plików"},
			"en": {0: "0 files", 1: "1 file", 21: "21 files"},
		}[language.code] {
			if got := countLabel(n, "file"); got != want {
				t.Errorf("%s %q != %q", language.code, got, want)
			}
		}
	}
}
