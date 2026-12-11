package main

import (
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

func TestDesktopLanguageCatalogs(t *testing.T) {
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
