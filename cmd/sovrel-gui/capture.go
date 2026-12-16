package main

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

func captureLabel(kind string) string {
	switch kind {
	case "inventory":
		return tr("Applications and schedule")
	case "image":
		return tr("Offline disk image")
	case "docker-volume":
		return tr("Docker volume")
	case "proxmox-vm":
		return "Proxmox VM"
	}
	return kind
}

func (u *desktopUI) systemBackups(data Overview) fyne.CanvasObject {
	kinds := []string{"inventory", "image"}
	if runtime.GOOS != "windows" {
		kinds = append(kinds, "docker-volume")
	}
	if runtime.GOOS == "linux" {
		kinds = append(kinds, "proxmox-vm")
	}
	labels := make([]string, len(kinds))
	for i, k := range kinds {
		labels[i] = captureLabel(k)
	}
	rows := container.NewVBox()
	job, src := field(""), field("")
	description := readout()
	selectFile := widget.NewButton(tr("Choose file…"), func() {
		dialog.ShowFileOpen(func(f fyne.URIReadCloser, err error) {
			if err != nil {
				u.message(tr("Choose file…"), err)
				return
			}
			if f != nil {
				defer f.Close()
				src.SetText(filepath.FromSlash(f.URI().Path()))
			}
		}, u.window)
	})
	input := container.NewBorder(nil, nil, nil, selectFile, src)
	add := widget.NewButtonWithIcon(tr("Add system backup"), theme.ContentAddIcon(), nil)
	kind := "inventory"
	valid := func(_ string) {
		if strings.TrimSpace(job.Text) != "" && (kind == "inventory" || src.Text != "") {
			add.Enable()
		} else {
			add.Disable()
		}
	}
	src.OnChanged = valid
	job.OnChanged = valid
	choice := widget.NewSelect(labels, nil)
	choice.OnChanged = func(_ string) {
		i := choice.SelectedIndex()
		if i < 0 || i >= len(kinds) {
			return
		}
		kind = kinds[i]
		src.SetText("")
		input.Show()
		selectFile.Hide()
		switch kind {
		case "inventory":
			input.Hide()
			description.SetText(tr("Lists installed applications and saves schedule settings. Does not copy the applications."))
		case "image":
			selectFile.Show()
			description.SetText(tr("Choose a standalone disk image. Keep the system that uses it shut down during backup."))
		case "docker-volume":
			description.SetText(tr("Enter a local volume name. Stop all writers before backup."))
		case "proxmox-vm":
			description.SetText(tr("Enter the numeric VM ID on this Proxmox host."))
		}
		input.Refresh()
		valid("")
	}
	choice.SetSelectedIndex(0)
	var render func([]app.DesktopCapture)
	change := func(args ...string) {
		if u.busy || u.privacy.locked {
			return
		}
		var updated app.DesktopPlanState
		u.actionForPlan("System backups", data.Plan, data.DisplayName, func() (string, error) {
			result, err := u.service.runAt(context.Background(), data.Config, append([]string{"capture"}, args...)...)
			if err == nil {
				updated, err = app.ReadDesktopPlan(data.Config)
			}
			return result, err
		}, func() {
			render(updated.Captures)
			if args[0] == "add" {
				job.SetText("")
				src.SetText("")
			}
		})
	}
	render = func(list []app.DesktopCapture) {
		rows.RemoveAll()
		for _, c := range list {
			text := c.Job + " · " + captureLabel(c.Kind)
			if c.Source != "" {
				text += "\n" + c.Source
			}
			remove := widget.NewButtonWithIcon(tr("Remove"), theme.DeleteIcon(), func() {
				showConfirmation(tr("Remove")+" · "+c.Job, tr("Its existing restore points stay available."), func(ok bool) {
					if ok {
						change("remove", c.Job)
					}
				}, u.window)
			})
			rows.Add(container.NewBorder(nil, nil, nil, remove, caption(text)))
		}
	}
	render(data.Captures)
	add.OnTapped = func() {
		args := []string{"add", strings.TrimSpace(job.Text), kind}
		if kind != "inventory" {
			args = append(args, src.Text)
		}
		change(args...)
	}
	return container.NewVBox(rows, widget.NewForm(formItem(tr("Backup name"), job)), choice, description, input, actionRow(add))
}
