package main

import (
	"context"
	"strconv"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

func (u *desktopUI) retentionSettings(data Overview, closeEditor func()) fyne.CanvasObject {
	const ageLabel, calendarLabel = "By age", "Daily, weekly and monthly"
	field := func(n int) *widget.Entry {
		entry := widget.NewEntry()
		entry.SetText(strconv.Itoa(n))
		return entry
	}
	days := field(data.RetentionDays)
	daily, weekly, monthly := field(7), field(4), field(12)
	age := widget.NewForm(widget.NewFormItem("Default age limit (days)", days))
	calendar := widget.NewForm(
		widget.NewFormItem("Days", daily),
		widget.NewFormItem("Weeks", weekly),
		widget.NewFormItem("Months", monthly),
	)
	choice := widget.NewSelect([]string{ageLabel, calendarLabel}, func(option string) {
		if option == calendarLabel {
			age.Hide()
			calendar.Show()
		} else {
			calendar.Hide()
			age.Show()
		}
	})
	if data.Retention == nil {
		choice.SetSelected(ageLabel)
	} else {
		daily.SetText(strconv.Itoa(data.Retention.Daily))
		weekly.SetText(strconv.Itoa(data.Retention.Weekly))
		monthly.SetText(strconv.Itoa(data.Retention.Monthly))
		choice.SetSelected(calendarLabel)
	}
	hint := readout()
	hint.SetText("Calendar periods use UTC. A count of 0 disables that tier.")
	save := widget.NewButton("Save retention", func() {
		args := []string{"--age-days", days.Text}
		if choice.Selected == calendarLabel {
			args = []string{"--daily", daily.Text, "--weekly", weekly.Text, "--monthly", monthly.Text}
		}
		for i := 1; i < len(args); i += 2 {
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				dialog.ShowInformation("Check the retention counts", "Enter whole numbers greater than or equal to zero.", u.window)
				return
			}
		}
		closeEditor()
		u.action("Save retention", func() (string, error) {
			return u.service.runAt(context.Background(), data.Config, append([]string{"retention", "set"}, args...)...)
		})
	})
	return container.NewVBox(choice, age, calendar, hint, container.NewHBox(save))
}

func (u *desktopUI) retentionPreview(data Overview, closeEditor func()) *widget.Button {
	return widget.NewButton("Retention preview", func() {
		closeEditor()
		var preview string
		u.actionWithCompletion("Retention preview", func() (string, error) {
			var err error
			preview, err = u.service.runAt(context.Background(), data.Config, "prune", "--dry-run")
			return preview, err
		}, func() {
			content := readout()
			content.TextStyle = fyne.TextStyle{Monospace: true}
			content.SetText(preview)
			window := dialog.NewCustom("Retention preview", "Done", container.NewVScroll(content), u.window)
			window.Resize(fyne.NewSize(800, 500))
			window.Show()
		})
	})
}

func (u *desktopUI) compressionSettings(data Overview, closeEditor func()) fyne.CanvasObject {
	const fast, balanced, off = "Fast (default)", "Balanced", "Off"
	profile := map[string]string{fast: "auto", balanced: "balanced", off: "off"}
	choice := widget.NewSelect([]string{fast, balanced, off}, nil)
	choice.SetSelected(fast)
	for label, value := range profile {
		if value == data.Compression {
			choice.SetSelected(label)
			break
		}
	}
	save := widget.NewButton("Save compression", func() {
		selected := profile[choice.Selected]
		closeEditor()
		u.action("Save compression", func() (string, error) {
			return u.service.runAt(context.Background(), data.Config, "config", "compression", selected)
		})
	})
	return container.NewVBox(choice, container.NewHBox(save))
}
