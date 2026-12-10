package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

const (
	localDestination = "Local folder"
	s3Destination    = "S3 bucket"
	smbDestination   = "SMB share"
)

type destinationForm struct {
	object                                                                                    *fyne.Container
	kind                                                                                      *widget.Select
	local, bucket, region, endpoint, access, secret, share, user, smbPassword, domain, prefix *widget.Entry
	revision                                                                                  uint64
}

func (u *desktopUI) destinationForm(recovering bool) *destinationForm {
	form := &destinationForm{
		local: field(""), bucket: field(""), region: field("eu-central-1"), endpoint: field(""), access: field(""), secret: password(),
		share: field(""), user: field(""), smbPassword: password(), domain: field(""), prefix: field(""),
	}
	options := []string{localDestination, s3Destination}
	if runtime.GOOS != "linux" {
		options = append(options, smbDestination)
	}
	form.kind = widget.NewSelect(options, nil)
	local := widget.NewForm(formItem("Folder", container.NewBorder(nil, nil, nil, widget.NewButton("Choose…", func() { u.chooseFolder(form.local.SetText) }), form.local)))
	form.local.SetPlaceHolder("Choose where backups are stored")
	form.share.SetPlaceHolder("//server/share")
	form.endpoint.SetPlaceHolder("Optional HTTPS endpoint")
	s3 := widget.NewForm(formItem("Bucket", form.bucket), formItem("Region", form.region), formItem("Access key ID", form.access), formItem("Secret access key", form.secret), formItem("Endpoint", form.endpoint))
	smb := widget.NewForm(formItem("Share", form.share), formItem("Username", form.user), formItem("Password", form.smbPassword), formItem("Domain", form.domain))
	discovery := widget.NewSelect(nil, form.share.SetText)
	discovery.PlaceHolder = "Select a connected share"
	discovery.Hide()
	var discover *widget.Button
	discover = widget.NewButton("Find connected shares", func() {
		discover.Disable()
		go func() {
			shares, err := u.service.DiscoverShares()
			u.dispatch(func() {
				discover.Enable()
				if err != nil {
					u.message("Find shares", err)
					return
				}
				if len(shares) == 0 {
					u.message("Find shares", errors.New("no connected shares were found. Enter the share address to connect"))
					return
				}
				discovery.SetOptions(shares)
				discovery.Show()
			})
		}()
	})
	smbSection := container.NewVBox(smb, container.NewHBox(discover), discovery)
	inputs := container.NewVBox(local, s3, smbSection)
	form.kind.OnChanged = func(value string) {
		form.revision++
		local.Hide()
		s3.Hide()
		smbSection.Hide()
		switch value {
		case localDestination:
			local.Show()
		case s3Destination:
			s3.Show()
		case smbDestination:
			smbSection.Show()
		}
		inputs.Refresh()
	}
	for _, entry := range []*widget.Entry{form.local, form.bucket, form.region, form.endpoint, form.access, form.secret, form.share, form.user, form.smbPassword, form.domain, form.prefix} {
		entry.OnChanged = func(string) { form.revision++ }
	}
	form.kind.SetSelected(localDestination)
	form.object = container.NewVBox(widget.NewForm(formItem("Storage", form.kind)), inputs)
	if recovering {
		form.prefix.SetPlaceHolder("Original prefix, if separate from the folder or share")
		form.object.Add(widget.NewForm(formItem("Repository prefix", form.prefix)))
	}
	return form
}

func (form *destinationForm) request() app.DesktopSetup {
	request := app.DesktopSetup{Prefix: strings.TrimSpace(form.prefix.Text)}
	switch form.kind.Selected {
	case localDestination:
		request.RepositoryType = "local"
		request.LocalPath = strings.TrimSpace(form.local.Text)
	case s3Destination:
		request.RepositoryType = "s3"
		request.Bucket, request.Region, request.Endpoint = form.bucket.Text, form.region.Text, form.endpoint.Text
		request.AccessKeyID, request.SecretAccessKey = form.access.Text, form.secret.Text
	case smbDestination:
		request.RepositoryType = "smb"
		request.SMBShare, request.SMBUser, request.SMBPassword, request.SMBDomain = form.share.Text, form.user.Text, form.smbPassword.Text, form.domain.Text
	}
	return request
}

func (form *destinationForm) clearSecrets() {
	form.secret.SetText("")
	form.smbPassword.SetText("")
}

type setupWizard struct {
	ui               *desktopUI
	dialog           *dialog.CustomDialog
	pages            []fyne.CanvasObject
	content          *fyne.Container
	heading, message *widget.Label
	back, next       *widget.Button
	step             int
	cancelCheck      context.CancelFunc
	working          bool
	replacement      bool
	planName         string

	sources                                            []string
	folders                                            *fyne.Container
	name, host, phrase, confirm, clock, retention, kit *widget.Entry
	destination                                        *destinationForm
	cipher, cadence                                    *widget.Select
	automatic                                          *widget.Check
	verify, prune                                      *widget.SelectEntry
	summary                                            *widget.Label
}

func (u *desktopUI) startNewPlan() {
	if u.busy || u.wizard != nil {
		return
	}
	needsSetup, needsRecovery := setupState(app.DefaultConfigPath())
	planName := ""
	if needsSetup {
		planName = "default"
	} else if u.overview.Plan != "" && u.overview.NeedsSetup {
		planName = u.overview.Plan
		needsRecovery = u.overview.NeedsRecovery
	}
	if planName != "" {
		if config, err := app.PlanConfigPath(app.DefaultConfigPath(), planName); err == nil && app.DesktopSetupPending(config) {
			u.actionWithCompletion("Finish plan setup", func() (string, error) { return u.service.ResumeSetup(planName) }, func() { u.showFirstBackup(planName, false) })
			return
		}
	}
	u.showWizard(planName, needsRecovery)
}

func (u *desktopUI) showWizard(planName string, reconnect bool) {
	wizard := &setupWizard{ui: u, planName: planName, replacement: reconnect}
	u.wizard = wizard
	wizard.build()
	wizard.dialog.Show()
}

func (w *setupWizard) build() {
	w.name, w.phrase, w.confirm = field(""), password(), password()
	host, _ := os.Hostname()
	if host == "" {
		host = "backup-host"
	}
	w.host, w.kit, w.clock, w.retention = field(host), field(""), field("02:15"), field("30")
	w.verify = scheduleEntry("7d", "24h", "7d", "30d", "off")
	w.prune = scheduleEntry("7d", "24h", "7d", "30d", "off")
	w.destination = w.ui.destinationForm(w.replacement)
	w.heading, w.message, w.summary = title(""), readout(), readout()
	w.folders = container.NewVBox(widget.NewLabel("Add at least one folder."))
	sourcePath := field("")
	sourcePath.SetPlaceHolder("Folder path")
	addPath := func(path string) {
		path = strings.TrimSpace(path)
		if !filepath.IsAbs(path) {
			w.message.SetText("Enter an absolute folder path or choose a folder.")
			return
		}
		w.addFolder(path)
		sourcePath.SetText("")
		w.message.SetText("")
	}
	sourcePath.OnSubmitted = addPath
	add := widget.NewButtonWithIcon("Add folder…", theme.ContentAddIcon(), func() { w.ui.chooseFolder(w.addFolder) })
	typePath := container.NewBorder(nil, nil, nil, widget.NewButton("Add path", func() { addPath(sourcePath.Text) }), sourcePath)
	folders := container.NewVBox(container.NewHBox(add), typePath, w.folders, widget.NewForm(formItem("Plan name", w.name)))
	destination := w.destination.object
	if w.replacement {
		kit := widget.NewButton("Choose kit…", func() { w.ui.chooseFolder(w.kit.SetText) })
		destination.Add(widget.NewForm(formItem("Recovery kit", container.NewBorder(nil, nil, nil, kit, w.kit))))
	}
	w.cipher = widget.NewSelect([]string{"AES-256-GCM", "XChaCha20-Poly1305", "Off (no file encryption)"}, nil)
	w.cipher.SetSelected("AES-256-GCM")
	w.phrase.SetPlaceHolder("At least 24 characters")
	w.confirm.SetPlaceHolder("Repeat the phrase")
	protection := readout()
	w.cipher.OnChanged = func(value string) {
		if encryptionMode(value) == "off" {
			protection.SetText("Files are readable at the destination. Sovrel still uses the phrase to protect local access and checks backup integrity.")
		} else {
			protection.SetText("Keep your phrase and recovery kit somewhere separate from this computer.")
		}
	}
	w.cipher.OnChanged(w.cipher.Selected)
	secretItems := []*widget.FormItem{formItem("Secret phrase", w.phrase), formItem("Confirm phrase", w.confirm)}
	if !w.replacement {
		secretItems = append([]*widget.FormItem{formItem("Encryption", w.cipher)}, secretItems...)
	}
	w.automatic = widget.NewCheck("Back up automatically", nil)
	w.cadence = widget.NewSelect([]string{"Daily", "Every 6 hours", "Every 12 hours", "Weekly"}, nil)
	w.cadence.SetSelected("Daily")
	toggle := func(enabled bool) {
		if enabled {
			w.cadence.Enable()
		} else {
			w.cadence.Disable()
		}
		if enabled && w.cadence.Selected == "Daily" {
			w.clock.Enable()
		} else {
			w.clock.Disable()
		}
	}
	w.automatic.OnChanged = toggle
	w.cadence.OnChanged = func(string) { toggle(w.automatic.Checked) }
	toggle(false)
	advanced := widget.NewAccordion(widget.NewAccordionItem("Advanced settings", widget.NewForm(formItem("Computer name", w.host), formItem("Keep backups for (days)", w.retention), formItem("Verify", w.verify), formItem("Clean up", w.prune))))
	w.pages = []fyne.CanvasObject{
		folders, destination,
		container.NewVBox(w.summary, widget.NewForm(secretItems...), protection, widget.NewSeparator(), w.automatic,
			widget.NewForm(formItem("Frequency", w.cadence), formItem("Daily at", w.clock)), advanced),
	}
	w.content = container.NewStack(w.pages...)
	w.back = widget.NewButton("Back", func() { w.render(w.step - 1) })
	w.next = widget.NewButton("Continue", w.advance)
	w.next.Importance = widget.HighImportance
	heading := "Create a backup plan"
	if w.replacement {
		heading = "Reconnect existing plan"
	}
	w.dialog = dialog.NewCustomWithoutButtons(heading, container.NewBorder(w.heading, w.message, nil, nil, container.NewVScroll(w.content)), w.ui.window)
	w.dialog.SetButtons([]fyne.CanvasObject{widget.NewButton("Cancel", w.dialog.Hide), w.back, w.next})
	w.dialog.SetOnClosed(func() {
		if w.cancelCheck != nil {
			w.cancelCheck()
		}
		if w.ui.wizard == w {
			w.ui.wizard = nil
		}
		w.clearSecrets()
	})
	size := w.ui.window.Canvas().Size()
	w.dialog.Resize(fyne.NewSize(min(size.Width-44, 670), min(size.Height-50, 625)))
	w.render(0)
}

func (w *setupWizard) clearSecrets() {
	w.destination.clearSecrets()
	w.phrase.SetText("")
	w.confirm.SetText("")
}

func (w *setupWizard) addFolder(path string) {
	path = filepath.Clean(path)
	for _, current := range w.sources {
		if path == current {
			return
		}
	}
	w.sources = append(w.sources, path)
	if w.name.Text == "" {
		w.name.SetText(folderLabel(path))
	}
	w.renderFolders()
}

func (w *setupWizard) renderFolders() {
	w.folders.Objects = nil
	for index, path := range w.sources {
		caption := readout()
		caption.SetText(path)
		remove := widget.NewButton("Remove", func() {
			w.sources = append(w.sources[:index], w.sources[index+1:]...)
			w.renderFolders()
		})
		w.folders.Add(container.NewBorder(nil, nil, nil, remove, caption))
	}
	w.folders.Refresh()
	w.pages[0].Refresh()
	w.content.Refresh()
}

func (w *setupWizard) render(step int) {
	if step < 0 || step >= len(w.pages) {
		return
	}
	w.step = step
	for index, page := range w.pages {
		if index == step {
			page.Show()
		} else {
			page.Hide()
		}
	}
	w.content.Refresh()
	w.heading.SetText([]string{"1 of 3 · Folders", "2 of 3 · Destination", "3 of 3 · Protection and schedule"}[step])
	w.message.SetText("")
	w.next.SetText("Continue")
	if step == 0 {
		w.back.Disable()
	} else {
		w.back.Enable()
	}
	if step == 2 {
		if w.replacement {
			w.next.SetText("Reconnect plan")
		} else {
			w.next.SetText("Create plan")
		}
		w.summary.SetText(strings.TrimSpace(w.name.Text) + " · " + countLabel(int64(len(w.sources)), "folder") + " · " + w.destination.kind.Selected)
	}
}

func (w *setupWizard) advance() {
	if w.working {
		return
	}
	switch w.step {
	case 0:
		if len(w.sources) == 0 || strings.TrimSpace(w.name.Text) == "" {
			w.message.SetText("Add a folder and enter a plan name.")
			return
		}
		w.render(1)
	case 1:
		w.checkDestination()
	case 2:
		w.submit()
	}
}

func (w *setupWizard) checkDestination() {
	request := w.destination.request()
	request.Sources = append([]string(nil), w.sources...)
	if w.replacement && (request.Prefix == "" || !filepath.IsAbs(strings.TrimSpace(w.kit.Text))) {
		w.message.SetText("Enter the original repository prefix and choose the recovery kit folder.")
		return
	}
	revision := w.destination.revision
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	w.cancelCheck = cancel
	w.working = true
	w.next.Disable()
	w.back.Disable()
	w.message.SetText("Checking access to the destination…")
	go func() {
		defer cancel()
		err := app.TestDesktopDestination(ctx, request)
		w.ui.dispatch(func() {
			if w.ui.wizard != w {
				return
			}
			w.working = false
			w.next.Enable()
			w.back.Enable()
			if revision != w.destination.revision {
				w.message.SetText("Destination changed. Continue to check the new settings.")
			} else if err != nil {
				w.ui.log("Destination test · " + destinationError(request, err))
				w.message.SetText(destinationHelp(err))
			} else {
				w.render(2)
			}
		})
	}()
}

func destinationHelp(err error) string {
	var invalid app.DesktopDestinationInputError
	if errors.As(err, &invalid) {
		return invalid.Error()
	}
	var apiError interface{ ErrorCode() string }
	if errors.As(err, &apiError) {
		switch apiError.ErrorCode() {
		case "SignatureDoesNotMatch", "InvalidAccessKeyId", "AccessDenied", "ExpiredToken", "InvalidToken", "InvalidTokenId":
			return "S3 refused access. Check the access keys, region and bucket permissions."
		case "NoSuchBucket", "NotFound":
			return "S3 could not find this bucket. Check the bucket name and endpoint."
		case "AuthorizationHeaderMalformed", "PermanentRedirect", "IncorrectEndpoint":
			return "This bucket uses a different region or endpoint. Check the destination settings."
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return "The destination folder does not exist. Choose an existing folder."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "The destination did not respond. Check the connection and try again."
	}
	return "Could not access the destination. Check the settings and see Activity for details."
}

func destinationError(request app.DesktopSetup, err error) string {
	message := err.Error()
	for _, secret := range []string{request.AccessKeyID, request.SecretAccessKey, request.SMBPassword, request.Phrase} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	return message
}

func (w *setupWizard) submit() {
	if len(w.phrase.Text) < 24 || w.phrase.Text != w.confirm.Text {
		w.message.SetText("Enter the same secret phrase twice. Use at least 24 characters.")
		return
	}
	days, err := strconv.Atoi(strings.TrimSpace(w.retention.Text))
	if err != nil || days < 1 || days > 36500 {
		w.message.SetText("Choose retention between 1 and 36500 days.")
		return
	}
	request := w.destination.request()
	request.DisplayName = strings.TrimSpace(w.name.Text)
	request.PlanName = w.planName
	if request.PlanName == "" {
		plans, err := w.ui.service.Plans()
		if err != nil {
			w.message.SetText(err.Error())
			return
		}
		request.PlanName = availablePlanName(request.DisplayName, plans)
	}
	request.Host, request.Sources = strings.TrimSpace(w.host.Text), append([]string(nil), w.sources...)
	request.Recover, request.RecoveryKit = w.replacement, strings.TrimSpace(w.kit.Text)
	request.Phrase, request.Encryption = w.phrase.Text, encryptionMode(w.cipher.Selected)
	request.BackupInterval, request.BackupTime = "off", w.clock.Text
	request.VerifyInterval, request.PruneInterval, request.RetentionDays = w.verify.Text, w.prune.Text, days
	automatic := w.automatic.Checked
	if automatic {
		request.BackupInterval = map[string]string{"Daily": "daily", "Every 6 hours": "6h", "Every 12 hours": "12h", "Weekly": "7d"}[w.cadence.Selected]
	}
	w.working = true
	w.next.Disable()
	w.back.Disable()
	w.message.SetText("Creating the backup plan…")
	go func() {
		result, err := w.ui.service.Setup(request)
		request.Phrase, request.SecretAccessKey, request.SMBPassword = "", "", ""
		var scheduleError error
		if err == nil && automatic {
			config, pathErr := app.PlanConfigPath(app.DefaultConfigPath(), request.PlanName)
			if pathErr != nil {
				scheduleError = pathErr
			} else {
				w.ui.dispatch(func() {
					w.message.SetText("Waiting for the background agent. Approve the system prompt if it appears.")
				})
				scheduleError = w.ui.ensureAgent(config)
			}
		}
		w.ui.dispatch(func() {
			w.working = false
			if err != nil {
				if w.ui.wizard == w {
					w.next.Enable()
					w.back.Enable()
					w.message.SetText(destinationError(w.destination.request(), err))
					if config, pathErr := app.PlanConfigPath(app.DefaultConfigPath(), request.PlanName); pathErr == nil && app.DesktopSetupPending(config) {
						w.next.SetText("Retry setup")
						w.back.Disable()
					}
				}
				return
			}
			w.ui.log(result)
			if w.ui.wizard == w {
				w.dialog.Hide()
			}
			w.ui.restore.resetPlan()
			w.ui.healthKnown, w.ui.healthError = false, ""
			w.ui.refresh()
			if scheduleError != nil {
				w.ui.message("Enable automatic backups", scheduleError)
				return
			}
			w.ui.showFirstBackup(request.PlanName, request.Recover)
		})
	}()
}

func (u *desktopUI) showFirstBackup(plan string, reconnected bool) {
	text := readout()
	kit, _ := app.DesktopRecoveryKit(plan)
	if reconnected {
		text.SetText("Your existing restore points are available.")
	} else {
		text.SetText("Copy your recovery kit to a safe place outside this computer. Run your first backup when you're ready.")
	}
	var ready *dialog.CustomDialog
	actions := container.NewHBox()
	if kit != "" && !reconnected {
		actions.Add(widget.NewButton("Open recovery kit", func() { u.openFolder(kit) }))
	}
	start := widget.NewButton("Back up now", func() { ready.Hide(); u.action("Backup", u.service.BackupNow) })
	start.Importance = widget.HighImportance
	actions.Add(start)
	ready = dialog.NewCustom("Backup plan ready", "Done", container.NewVBox(text, actions), u.window)
	ready.Resize(fyne.NewSize(460, 190))
	ready.Show()
}

func encryptionMode(label string) string {
	switch label {
	case "AES-256-GCM":
		return "aes-256-gcm"
	case "XChaCha20-Poly1305":
		return "xchacha20-poly1305"
	case "Off (no file encryption)":
		return "off"
	default:
		return label
	}
}

func availablePlanName(label string, plans []app.Plan) string {
	base := strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(label)), "-")
	base = base[:min(len(base), 52)]
	if base == "" || base == "default" {
		base = "backup"
	}
	taken := make(map[string]bool, len(plans))
	for _, plan := range plans {
		taken[strings.ToLower(plan.Name)] = true
	}
	candidate := base
	for n := 2; taken[candidate]; n++ {
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
	return candidate
}
