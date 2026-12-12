package main

import (
	"context"
	"strconv"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/vault"
)

func encryptionLabel(mode string) string {
	switch mode {
	case vault.EncryptionAES:
		return "AES-256-GCM"
	case vault.EncryptionXChaCha:
		return "XChaCha20-Poly1305"
	case vault.EncryptionOff:
		return tr("Off (no file encryption)")
	default:
		return "—"
	}
}

const fastCompression = "Fast (default)"

var compressionProfiles = map[string]string{
	fastCompression: "auto",
	"Balanced":      "balanced",
	"Off":           "off",
}

func compressionLabel(profile string) string {
	for label, value := range compressionProfiles {
		if profile == value {
			return label
		}
	}
	return fastCompression
}

func (u *desktopUI) retentionSettings(data Overview, closeEditor func()) fyne.CanvasObject {
	const ageLabel, calendarLabel = "By age", "Daily, weekly and monthly"
	field := func(n int) *widget.Entry {
		entry := widget.NewEntry()
		entry.SetText(strconv.Itoa(n))
		return entry
	}
	days := field(data.RetentionDays)
	daily, weekly, monthly := field(7), field(4), field(12)
	age := widget.NewForm(widget.NewFormItem(tr("Default age limit (days)"), days))
	calendar := widget.NewForm(
		widget.NewFormItem(tr("Days"), daily),
		widget.NewFormItem(tr("Weeks"), weekly),
		widget.NewFormItem(tr("Months"), monthly),
	)
	choice := newLocalizedSelect([]string{ageLabel, calendarLabel}, func(option string) {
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
	hint.SetText(tr("Calendar periods use UTC. A count of 0 disables that tier."))
	save := widget.NewButton(tr("Save retention"), func() {
		args := []string{"--age-days", days.Text}
		if choice.selectedKey() == calendarLabel {
			args = []string{"--daily", daily.Text, "--weekly", weekly.Text, "--monthly", monthly.Text}
		}
		for i := 1; i < len(args); i += 2 {
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				dialog.ShowInformation(tr("Check the retention counts"), tr("Enter whole numbers greater than or equal to zero."), u.window)
				return
			}
		}
		closeEditor()
		u.action("Save retention", func() (string, error) {
			return u.service.runAt(context.Background(), data.Config, append([]string{"retention", "set"}, args...)...)
		})
	})
	return container.NewVBox(choice.Select, age, calendar, hint, container.NewHBox(save))
}

func (u *desktopUI) retentionPreview(data Overview, closeEditor func()) *widget.Button {
	return widget.NewButton(tr("Retention preview"), func() {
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
			window := dialog.NewCustom(tr("Retention preview"), tr("Done"), container.NewVScroll(content), u.window)
			window.Resize(fyne.NewSize(800, 500))
			window.Show()
		})
	})
}

func (u *desktopUI) compressionSettings(data Overview, closeEditor func()) fyne.CanvasObject {
	choice := newLocalizedSelect([]string{fastCompression, "Balanced", "Off"}, nil)
	choice.SetSelected(compressionLabel(data.Compression))
	save := widget.NewButton(tr("Save compression"), func() {
		selected := compressionProfiles[choice.selectedKey()]
		closeEditor()
		u.action("Save compression", func() (string, error) {
			return u.service.runAt(context.Background(), data.Config, "config", "compression", selected)
		})
	})
	return container.NewVBox(choice.Select, container.NewHBox(save))
}
