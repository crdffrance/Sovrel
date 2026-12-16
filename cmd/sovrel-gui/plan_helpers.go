package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sovrel.local/sovrel/internal/app"
	"strings"
)

// Only show paths. Probing Desktop, Documents or cloud folders here could
// trigger permissions before the user has selected anything.
func (w *setupWizard) suggestFolders() fyne.CanvasObject {
	button := widget.NewButton(tr("Suggested folders"), func() {
		home, err := os.UserHomeDir()
		if err != nil {
			w.ui.message("Suggested folders", err)
			return
		}
		paths := []string{filepath.Join(home, "Documents"), filepath.Join(home, "Pictures"), filepath.Join(home, "Desktop"), filepath.Join(home, "Downloads")}
		switch runtime.GOOS {
		case "windows":
			if drive := filepath.VolumeName(home); drive != "" {
				paths = append(paths, filepath.Join(drive+string(filepath.Separator), "inetpub", "wwwroot"))
			}
		case "linux":
			paths = append(paths, "/var/www", "/etc", "/var/backups")
		case "darwin":
			paths = append(paths, filepath.Join(home, "Sites"))
		}
		body := container.NewVBox()
		var box dialog.Dialog
		for _, p := range paths {
			if !slices.Contains(w.sources, p) {
				body.Add(widget.NewButton(p, func() { box.Hide(); w.addFolder(p) }))
			}
		}
		box = dialog.NewCustom(tr("Suggested folders"), tr("Cancel"), container.NewVScroll(body), w.ui.window)
		box.Resize(fyne.NewSize(530, 330))
		box.Show()
	})
	return button
}

func (u *desktopUI) editExclusions(source app.DesktopSource, save func([]string)) {
	list := widget.NewMultiLineEntry()
	list.SetMinRowsVisible(5)
	list.SetText(strings.Join(source.Exclude, "\n"))
	help := readout()
	help.SetText(tr("One relative pattern per line. Matching files and folders will be omitted from future backups."))
	patterns := []string{"**/*.tmp", "**/.DS_Store", "**/Thumbs.db", "**/__pycache__", "**/node_modules"}
	if runtime.GOOS == "windows" {
		patterns[1], patterns[2] = patterns[2], patterns[1]
	}
	suggestions := container.NewVBox()
	for _, p := range patterns {
		suggestions.Add(widget.NewButton(p, func() {
			s := strings.TrimRight(list.Text, "\n")
			if slices.Contains(strings.Split(s, "\n"), p) {
				return
			}
			if s != "" {
				s += "\n"
			}
			list.SetText(s + p)
		}))
	}
	body := container.NewVBox(caption(source.Path), help, list, widget.NewAccordion(widget.NewAccordionItem(tr("Suggestions"), suggestions)))
	box := dialog.NewCustomConfirm(tr("Exclusions"), tr("Save"), tr("Cancel"), container.NewVScroll(body), func(ok bool) {
		if !ok {
			return
		}
		var next []string
		for _, line := range strings.Split(list.Text, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if line != "" && !slices.Contains(next, line) {
				next = append(next, line)
			}
		}
		if !slices.Equal(source.Exclude, next) {
			save(next)
		}
	}, u.window)
	box.Resize(fyne.NewSize(580, 450))
	box.Show()
}

func (u *desktopUI) editTemplate(plan app.Plan) {
	current, err := app.ExportSchedule(plan.Config)
	if err != nil {
		u.message("Schedule template", err)
		return
	}
	note := readout()
	note.SetText(tr("Copy settings between plans. Sources, destinations, credentials and retention remain unchanged."))
	view := widget.NewLabelWithStyle(current, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
	box := dialog.NewCustomWithoutButtons(tr("Schedule template"), container.NewBorder(note, nil, nil, nil, container.NewScroll(view)), u.window)
	copyButton := widget.NewButton(tr("Copy schedule"), func() { u.app.Clipboard().SetContent(current); box.Hide() })
	paste := widget.NewButton(tr("Preview from clipboard"), func() {
		details, apply, e := app.PreviewSchedule(plan.Config, u.app.Clipboard().Content())
		if e != nil {
			u.message("Schedule template", e)
			return
		}
		details, _, _ = strings.Cut(details, "Preview only.")
		details = strings.Replace(details, "Current automation", tr("Current schedule"), 1)
		details = strings.Replace(details, "Proposed automation", tr("Proposed schedule"), 1)
		text := widget.NewLabelWithStyle(details, fyne.TextAlignLeading, fyne.TextStyle{Monospace: true})
		preview := dialog.NewCustomConfirm(tr("Schedule template"), tr("Save"), tr("Cancel"), container.NewScroll(text), func(ok bool) {
			if !ok {
				return
			}
			if e := apply(); e != nil {
				u.message("Schedule template", e)
				return
			}
			box.Hide()
			u.refresh()
		}, u.window)
		preview.Resize(fyne.NewSize(560, 500))
		preview.Show()
	})
	box.SetButtons([]fyne.CanvasObject{widget.NewButton(tr("Cancel"), box.Hide), copyButton, paste})
	box.Resize(fyne.NewSize(580, 430))
	box.Show()
}
