package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"strconv"
	"strings"
)

func (u *desktopUI) editAlerts(p app.Plan) {
	a, err := app.PlanAlertSettings(p.Config)
	if err != nil {
		u.message("External alerts", err)
		return
	}
	secret := func(s string) *widget.Entry { e := password(); e.SetText(s); return e }
	hooks, discord, token, pw := secret(a.Webhook), secret(a.Discord), secret(a.TelegramToken), secret(a.SMTPPassword)
	chat, host, user, from, to := field(a.TelegramChat), field(a.SMTPHost), field(a.SMTPUser), field(a.From), field(a.To)
	minFree := field(strconv.FormatInt(a.MinFreeMiB, 10))
	reports := widget.NewSelect([]string{tr("Off"), tr("Daily"), tr("Weekly")}, nil)
	reports.SetSelectedIndex(map[string]int{"daily": 1, "weekly": 2}[a.Summary])
	options := widget.NewForm(formItem(tr("Summary"), reports), formItem(tr("Low free space (MiB)"), minFree))
	channels := widget.NewAccordion(
		widget.NewAccordionItem("HTTPS", widget.NewForm(formItem("Webhook", hooks), formItem("Discord", discord))),
		widget.NewAccordionItem("Telegram", widget.NewForm(formItem("Bot token", token), formItem("Chat ID", chat))),
		widget.NewAccordionItem("SMTP · TLS 465", widget.NewForm(formItem(tr("Host"), host), formItem(tr("User"), user), formItem(tr("Password"), pw), formItem(tr("From"), from), formItem(tr("To"), to))),
	)
	warn := readout()
	warn.SetText(tr("The agent sends the host name, status and totals to these recipients. Credentials are saved in the plan configuration."))
	errorText := readout()
	content := container.NewBorder(warn, errorText, nil, nil, container.NewVScroll(container.NewVBox(options, channels)))
	box := dialog.NewCustomWithoutButtons(tr("External alerts")+" · "+p.Name, content, u.window)
	box.SetOnClosed(func() {
		for _, e := range []*widget.Entry{hooks, discord, token, pw, chat, user, from, to} {
			e.SetText("")
		}
	})
	apply := func(next app.AlertSettings) {
		if e := app.SavePlanAlerts(p.Config, a, next); e != nil {
			errorText.SetText(e.Error())
			return
		}
		box.Hide()
		u.refresh()
	}
	save := widget.NewButton(tr("Save"), func() {
		n, e := strconv.ParseInt(strings.TrimSpace(minFree.Text), 10, 64)
		if e != nil || n < 0 {
			errorText.SetText(tr("Low free space (MiB)"))
			return
		}
		apply(app.AlertSettings{
			Webhook: strings.TrimSpace(hooks.Text), Discord: strings.TrimSpace(discord.Text), TelegramToken: strings.TrimSpace(token.Text), TelegramChat: strings.TrimSpace(chat.Text),
			SMTPHost: strings.TrimSpace(host.Text), SMTPUser: user.Text, SMTPPassword: pw.Text, From: strings.TrimSpace(from.Text), To: strings.TrimSpace(to.Text),
			Summary: []string{"", "daily", "weekly"}[reports.SelectedIndex()], MinFreeMiB: n,
		})
	})
	save.Importance = widget.HighImportance
	disable := widget.NewButton(tr("Disable alerts"), func() {
		showConfirmation(tr("Disable alerts"), tr("Remove all external alert settings from this plan?"), func(ok bool) {
			if ok {
				apply(app.AlertSettings{})
			}
		}, u.window)
	})
	if a == (app.AlertSettings{}) {
		disable.Hide()
	}
	box.SetButtons([]fyne.CanvasObject{disable, widget.NewButton(tr("Cancel"), box.Hide), save})
	size := u.window.Canvas().Size()
	box.Resize(fyne.NewSize(min(600, size.Width-40), min(580, size.Height-40)))
	box.Show()
}
