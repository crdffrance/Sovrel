package main

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

// A file-manager request is a search hint, never a restore authorization.
func (u *desktopUI) fileRequest(path string) {
	if path == "" {
		return
	}
	u.showDesktopWindow()
	u.window.RequestFocus()
	if u.privacy.locked {
		u.pendingSource = path
		return
	}
	if !u.canSaveFileCopy() {
		dialog.ShowInformation(tr("File versions"), tr("Finish the current operation first."), u.window)
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	var versions []app.RestoreSearchResult
	var box *dialog.CustomDialog
	label := caption(tr("Searching restore points…"))
	progress := u.bar(true)
	progress.Show()
	list := widget.NewList(func() int { return len(versions) }, func() fyne.CanvasObject { return newSummaryRow() }, func(i int, o fyne.CanvasObject) {
		v := versions[i]
		o.(*summaryRow).set(u.versionHeading(v), v.Path+" · "+displayBytes(v.Size))
	})
	list.OnSelected = func(index int) {
		if index < 0 || index >= len(versions) {
			return
		}
		hit := versions[index]
		box.Hide()
		config, e := app.PlanConfigPath(app.DefaultConfigPath(), hit.Plan)
		if e != nil {
			u.message(tr("Restore"), e)
			return
		}
		u.saveFileCopy(hit, config)
	}
	source := caption(path)
	source.Truncation = fyne.TextTruncateEllipsis
	source.Wrapping = fyne.TextWrapOff
	box = dialog.NewCustom(tr("File versions"), tr("Close"), container.NewBorder(container.NewVBox(source, label, progressTrack(progress)), nil, nil, nil, list), u.window)
	closed := false
	box.SetOnClosed(func() { closed = true; stop(); progress.Hide() })
	size := u.window.Canvas().Size()
	box.Resize(fyne.NewSize(min(size.Width-48, 720), min(size.Height-62, 510)))
	box.Show()
	go func() {
		defer stop()
		hits, err := app.VersionsForSource(ctx, app.DefaultConfigPath(), path)
		u.dispatch(func() {
			if closed {
				return
			}
			progress.Hide()
			versions = hits
			list.Refresh()
			if err != nil {
				label.SetText(tr("Some plans were unavailable. Results are incomplete."))
				return
			}
			label.SetText(versionCountLabel(len(hits), true))
		})
	}()
}

func versionCountLabel(count int, exact bool) string {
	switch {
	case count == 0 && exact:
		return tr("No saved versions found for this file.")
	case count == 0:
		return tr("No matching files or folders.")
	case count >= 250:
		return tr("Showing the latest 250 matches.")
	}
	return fmt.Sprintf("%s · %d", tr("Versions found"), count)
}

// A plan can have multiple points in the same minute, even in the same second.
func (u *desktopUI) versionHeading(hit app.RestoreSearchResult) string {
	s := hit.Snapshot
	return dateTime(s.Created) + s.Created.Local().Format(":05") + " · " +
		u.restorePlanName(hit.Plan) + " · " + s.ID[:min(8, len(s.ID))]
}

func (u *desktopUI) restorePlanName(id string) string {
	for _, plan := range u.lastPlans {
		if plan.Name == id && plan.DisplayName != "" {
			return plan.DisplayName
		}
	}
	if u.overview.Plan == id {
		return displayPlan(id, u.overview.DisplayName)
	}
	return displayPlan(id, "")
}

func (u *desktopUI) canSaveFileCopy() bool {
	return !u.privacy.locked && !u.busy && u.wizard == nil && u.recoveryWizard == nil &&
		u.restore.recovery == nil && !u.restore.history.FromReplica
}

// Both the file manager and Explore use the stored archive path for reading.
// A different name can be supplied for the copy, never for the lookup.
func (u *desktopUI) saveFileCopy(hit app.RestoreSearchResult, config string) {
	if u.privacy.locked {
		return
	}
	if !u.canSaveFileCopy() {
		dialog.ShowInformation(tr("File versions"), tr("Finish the current operation first."), u.window)
		return
	}
	folder, name := field(""), field(path.Base(hit.Path))
	folder.SetPlaceHolder(tr("Choose an existing folder or enter its full path."))
	choose := widget.NewButton(tr("Choose folder…"), func() { u.chooseFolder(folder.SetText) })
	issue := readout()
	hint := accentLabel(issue, theme.ColorNameError)
	hint.Hide()
	origin := caption(hit.Path)
	origin.Wrapping = fyne.TextWrapBreak
	heading := title(u.versionHeading(hit))
	heading.Wrapping = fyne.TextWrapBreak
	body := container.NewVBox(heading, origin,
		caption(tr("Restore to")), container.NewBorder(nil, nil, nil, choose, folder),
		caption(tr("File name")), name,
		caption(tr("Existing files are kept. A number is added if the name is taken. Only file contents are restored.")), hint)
	box := dialog.NewCustomWithoutButtons(tr("Save a copy…"), container.NewVScroll(body), u.window)
	save := widget.NewButton(tr("Save"), nil)
	save.Importance = widget.HighImportance
	validate := func() (string, error) {
		clean := filepath.Clean(folder.Text)
		canonical := folder.Text == clean || folder.Text == clean+string(filepath.Separator)
		if !filepath.IsAbs(folder.Text) || !canonical || strings.ContainsAny(folder.Text, "\r\n\x00") {
			return "", fmt.Errorf("%s", tr("Choose an existing folder or enter its full path."))
		}
		return singleRestorePath(folder.Text, name.Text)
	}
	changed := func(string) {
		if _, err := validate(); err != nil {
			save.Disable()
			if folder.Text != "" {
				issue.SetText(err.Error())
				hint.Show()
			} else {
				hint.Hide()
			}
			return
		}
		hint.Hide()
		save.Enable()
	}
	name.OnChanged, folder.OnChanged = changed, changed
	changed("")
	save.OnTapped = func() {
		if u.privacy.locked {
			return
		}
		if !u.canSaveFileCopy() {
			issue.SetText(tr("Finish the current operation first."))
			hint.Show()
			return
		}
		target, err := validate()
		if err != nil {
			changed("")
			return
		}
		box.Hide()
		u.actionForPlan("Restore", hit.Plan, u.restorePlanName(hit.Plan), func() (string, error) {
			return u.service.runAt(context.Background(), config, "restore", hit.Snapshot.ID, "--path", hit.Path, "--save-as", target, "--keep-both")
		}, func() {
			u.restore.openResult.OnTapped = func() { u.openFolder(filepath.Dir(target)) }
			u.restore.openResult.Show()
		})
	}
	box.SetButtons([]fyne.CanvasObject{widget.NewButton(tr("Cancel"), box.Hide), save})
	size := u.window.Canvas().Size()
	box.Resize(fyne.NewSize(min(size.Width-48, 680), min(size.Height-62, 430)))
	box.Show()
}
