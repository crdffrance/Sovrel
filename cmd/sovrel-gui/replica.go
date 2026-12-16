package main

import (
	"context"
	"strconv"

	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

func (u *desktopUI) addReplica(plan app.Plan) {
	form := u.storageForm(false, true)
	mode := widget.NewSelect([]string{"off", "governance", "compliance"}, nil)
	mode.SetSelected("off")
	days := field("30")
	prefix := field(app.DefaultReplicaPrefix)
	settings := widget.NewForm(formItem(tr("Repository prefix"), prefix), formItem("S3 Object Lock", mode), formItem(tr("Days"), days))
	days.Disable()
	mode.OnChanged = func(v string) {
		if v == "off" {
			days.Disable()
		} else {
			days.Enable()
		}
	}
	form.onChange = func() {
		if form.kind.selectedKey() != s3Destination {
			mode.SetSelected("off")
			mode.Disable()
		} else {
			mode.Enable()
		}
	}
	mode.Disable()
	prefix.OnChanged = func(string) { form.invalidateCheck() }
	form.test.OnTapped = func() {
		r := form.request()
		if r.RepositoryType != "local" {
			r.Prefix = prefix.Text
		}
		form.checkAccess(u, r, nil)
	}
	add := widget.NewButton(tr("Add a second copy"), nil)
	d := u.panel("Second copy", container.NewVScroll(container.NewVBox(form.object, settings, caption(tr("Use a separate destination. Future backups require both copies. Removing a primary snapshot does not remove its second copy.")), add)))
	d.SetOnClosed(func() { form.stopCheck(); form.clearSecrets() })
	add.OnTapped = func() {
		request := form.request()
		request.Prefix = prefix.Text
		selected := mode.Selected
		n := 0
		if selected == "off" {
			selected = ""
		} else {
			value, e := strconv.Atoi(days.Text)
			if e != nil || value < 1 || value > 36500 {
				form.setCheckStatus(tr("Choose 1 to 36500 days."))
				return
			}
			n = value
		}
		warning := tr("Verify and copy the entire repository to this destination? This can take time and incur storage costs.")
		if selected != "" {
			warning += "\n" + tr("Object Lock can prevent deletion until the retention period ends, even for an administrator.") + "\n" + selected + " · " + strconv.Itoa(n) + " d"
		}
		newConfirmation(tr("Second copy"), warning, func(ok bool) {
			if !ok {
				return
			}
			d.Hide()
			u.actionForPlan("Second copy", plan.Name, "", func() (string, error) {
				return "", app.AddReplica(context.Background(), plan.Config, request, selected, n)
			}, nil)
		}, u.window).Show()
	}
}
