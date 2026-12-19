package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/lang"
	"fyne.io/fyne/v2/widget"
)

// Fyne resolves its select placeholder using the system locale before
// Sovrel applies the plan's language. Its French catalog lacks this key.
func init() {
	if err := lang.AddTranslationsForLocale([]byte(`{"(Select one)":"(Choisir une option)"}`), fyne.Locale("fr")); err != nil {
		fyne.LogError("Could not register the French select placeholder", err)
	}
}

const prefLanguage = "desktop.language"

type desktopLanguage struct {
	code string
	name string
}

var desktopLanguages = []desktopLanguage{
	{"en", "English"},
	{"fr", "Français"},
	{"es", "Español"},
	{"de", "Deutsch"},
	{"it", "Italiano"},
	{"pt", "Português"},
	{"nl", "Nederlands"},
	{"pl", "Polski"},
	{"sv", "Svenska"},
	{"uk", "Українська"},
}

//go:embed languages/*.json
var languageFiles embed.FS

// Loaded before the window and agent monitor start. Changing the preference
// applies to the next app launch, so open dialogs and operations keep one language.
var desktopMessages map[string]string

func selectedDesktopLanguage(preferences fyne.Preferences) desktopLanguage {
	code := preferences.StringWithFallback(prefLanguage, "en")
	for _, language := range desktopLanguages {
		if language.code == code {
			return language
		}
	}
	return desktopLanguages[0]
}

func loadDesktopMessages(code string) (map[string]string, error) {
	if code == "en" {
		return nil, nil
	}
	data, err := languageFiles.ReadFile("languages/" + code + ".json")
	if err != nil {
		return nil, err
	}
	var messages map[string]string
	if err := json.Unmarshal(data, &messages); err != nil {
		return nil, err
	}
	messages["@locale"] = code
	return messages, nil
}

func weekdayNames() []string {
	names := strings.Fields(tr("Mo Tu We Th Fr Sa Su"))
	if len(names) != 7 {
		return []string{"Mo", "Tu", "We", "Th", "Fr", "Sa", "Su"}
	}
	return names
}
func shortDate(t time.Time) string {
	months := strings.Fields(tr("Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec"))
	if len(months) != 12 {
		return t.Format("2006-01-02")
	}
	return fmt.Sprintf("%d %s %d", t.Day(), months[t.Month()-1], t.Year())
}
func tr(message string, args ...any) string {
	return translateMessage(desktopMessages, message, args...)
}

func translateMessage(messages map[string]string, message string, args ...any) string {
	if translated := messages[message]; translated != "" {
		message = translated
	}
	if len(args) == 0 {
		return message
	}
	return fmt.Sprintf(message, args...)
}

func desktopLanguageSelect(preferences fyne.Preferences, selected func()) *widget.Select {
	names := make([]string, 0, len(desktopLanguages))
	for _, language := range desktopLanguages {
		names = append(names, language.name)
	}
	control := widget.NewSelect(names, nil)
	control.SetSelected(selectedDesktopLanguage(preferences).name)
	control.OnChanged = func(name string) {
		for _, language := range desktopLanguages {
			if language.name == name {
				preferences.SetString(prefLanguage, language.code)
				selected()
				return
			}
		}
	}
	return control
}

// localizedSelect keeps option values in their original form for persisted
// settings and command arguments, while showing the translated labels.
type localizedSelect struct {
	*widget.Select
	keys []string
}

func newLocalizedSelect(keys []string, changed func(string)) *localizedSelect {
	labels := make([]string, len(keys))
	for i, key := range keys {
		labels[i] = tr(key)
	}
	control := &localizedSelect{Select: widget.NewSelect(labels, nil), keys: keys}
	control.setOnChanged(changed)
	return control
}

func (s *localizedSelect) selectedKey() string {
	if index := s.SelectedIndex(); index >= 0 {
		return s.keys[index]
	}
	return ""
}

func (s *localizedSelect) SetSelected(key string) {
	for i, option := range s.keys {
		if option == key {
			s.SetSelectedIndex(i)
			return
		}
	}
}

func (s *localizedSelect) setOnChanged(changed func(string)) {
	if changed == nil {
		s.OnChanged = nil
		return
	}
	s.OnChanged = func(string) { changed(s.selectedKey()) }
}

func newConfirmation(title, message string, callback func(bool), parent fyne.Window) *dialog.ConfirmDialog {
	confirmation := dialog.NewConfirm(title, message, callback, parent)
	confirmation.SetConfirmText(tr("Yes"))
	confirmation.SetDismissText(tr("No"))
	return confirmation
}

func showConfirmation(title, message string, callback func(bool), parent fyne.Window) {
	newConfirmation(title, message, callback, parent).Show()
}
