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
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

const (
	localDestination = "Local folder"
	s3Destination    = "S3 bucket"
	smbDestination   = "SMB share"
)

const remoteDestination = "Cloud / SFTP"

var remoteNames = []string{"SFTP", "WebDAV", "Google Drive", "OneDrive", "Backblaze B2"}
var remoteTypes = map[string]string{"SFTP": "sftp", "WebDAV": "webdav", "Google Drive": "drive", "OneDrive": "onedrive", "Backblaze B2": "b2"}

type destinationForm struct {
	remoteType                                                                                *widget.Select
	remoteProfile, remoteCA                                                                   *widget.Entry
	wait                                                                                      *motionBar
	object                                                                                    *fyne.Container
	kind                                                                                      *localizedSelect
	local, bucket, region, endpoint, access, secret, share, user, smbPassword, domain, prefix *widget.Entry
	test                                                                                      *widget.Button
	checkStatus                                                                               *widget.Label
	cancelCheck                                                                               context.CancelFunc
	revision                                                                                  uint64
	recovering                                                                                bool
	onChange                                                                                  func()
}

func (u *desktopUI) destinationForm(recovering bool) *destinationForm {
	return u.storageForm(recovering, false)
}
func (u *desktopUI) storageForm(recovering, allowRemote bool) *destinationForm {
	form := &destinationForm{
		local: field(""), bucket: field(""), region: field("eu-central-1"), endpoint: field(""), access: field(""), secret: password(),
		share: field(""), user: field(""), smbPassword: password(), domain: field(""), prefix: field(""),
		recovering: recovering,
	}
	form.wait = u.bar(true)
	form.checkStatus = readout()
	form.checkStatus.Hide()
	form.test = widget.NewButton(tr("Test destination"), func() { form.checkAccess(u, form.request(), nil) })
	options := []string{localDestination, s3Destination}
	if runtime.GOOS != "linux" {
		options = append(options, smbDestination)
	}
	if allowRemote {
		options = append(options, remoteDestination)
	}
	form.kind = newLocalizedSelect(options, nil)
	local := widget.NewForm(formItem(tr("Folder"), container.NewBorder(nil, nil, nil, widget.NewButton(tr("Choose…"), func() { u.chooseFolder(form.local.SetText) }), form.local)))
	form.local.SetPlaceHolder(tr("Choose where backups are stored"))
	form.share.SetPlaceHolder("smb://server/share/folder")
	if runtime.GOOS == "windows" {
		form.share.SetPlaceHolder(`\\server\share\folder`)
	}
	form.user.SetPlaceHolder(tr(`username or DOMAIN\username`))
	form.endpoint.SetPlaceHolder(tr("Optional HTTPS endpoint"))
	s3 := widget.NewForm(formItem(tr("Bucket"), form.bucket), formItem(tr("Region"), form.region), formItem(tr("Access key ID"), form.access), formItem(tr("Secret access key"), form.secret), formItem(tr("Endpoint"), form.endpoint))
	smb := widget.NewForm(formItem(tr("Share path"), form.share), formItem(tr("Username"), form.user), formItem(tr("Password"), form.smbPassword), formItem(tr("Domain (optional)"), form.domain))
	discovery := widget.NewSelect(nil, form.share.SetText)
	discovery.PlaceHolder = tr("Select a connected share")
	discovery.Hide()
	var discover *widget.Button
	discover = widget.NewButton(tr("Find connected shares"), func() {
		discover.Disable()
		discover.SetText(tr("Finding connected shares…"))
		go func() {
			shares, err := u.service.DiscoverShares()
			u.dispatch(func() {
				discover.SetText(tr("Find connected shares"))
				discover.Enable()
				if err != nil {
					u.message(tr("Find shares"), err)
					return
				}
				if len(shares) == 0 {
					u.message(tr("Find shares"), errors.New(tr("no connected shares were found. Enter the share address to connect")))
					return
				}
				discovery.SetOptions(shares)
				discovery.Show()
			})
		}()
	})
	smbSection := container.NewVBox(smb, container.NewHBox(discover), discovery)
	form.remoteType = widget.NewSelect(remoteNames, nil)
	form.remoteProfile, form.remoteCA = field(""), field("")
	pick := func(e *widget.Entry) fyne.CanvasObject {
		choose := widget.NewButton(tr("Choose file…"), func() {
			dialog.ShowFileOpen(func(f fyne.URIReadCloser, err error) {
				if err != nil {
					u.message(tr("Choose file…"), err)
					return
				}
				if f != nil {
					defer f.Close()
					e.SetText(f.URI().Path())
				}
			}, u.window)
		})
		return container.NewBorder(nil, nil, nil, choose, e)
	}
	ca := widget.NewForm(formItem(tr("CA certificate (optional)"), pick(form.remoteCA)))
	ca.Hide()
	remoteHelp := readout()
	remoteHelp.SetText(tr("Install rclone and select a private configuration containing only the [sovrel] profile. For B2, enter bucket/folder as the prefix."))
	remote := container.NewVBox(remoteHelp, widget.NewForm(formItem(tr("Provider"), form.remoteType), formItem("rclone.conf", pick(form.remoteProfile))), ca)
	form.remoteType.SetSelected("SFTP")
	form.remoteType.OnChanged = func(name string) {
		if name == "WebDAV" {
			ca.Show()
		} else {
			ca.Hide()
		}
		form.invalidateCheck()
	}
	inputs := container.NewVBox(local, s3, smbSection, remote)
	optionsRow := container.NewGridWithColumns(len(options))
	buttons := make([]*widget.Button, len(options))
	for i, option := range options {
		icon := theme.StorageIcon()
		if option == localDestination {
			icon = theme.FolderIcon()
		} else if option == s3Destination {
			icon = theme.UploadIcon()
		}
		buttons[i] = widget.NewButtonWithIcon(tr(option), icon, func() { form.kind.SetSelected(option) })
		optionsRow.Add(buttons[i])
	}
	form.kind.setOnChanged(func(value string) {
		for i, b := range buttons {
			b.Importance = widget.MediumImportance
			if options[i] == value {
				b.Importance = widget.HighImportance
			}
			b.Refresh()
		}
		form.invalidateCheck()
		local.Hide()
		s3.Hide()
		smbSection.Hide()
		remote.Hide()
		switch value {
		case remoteDestination:
			remote.Show()
		case localDestination:
			local.Show()
		case s3Destination:
			s3.Show()
		case smbDestination:
			smbSection.Show()
		}
		inputs.Refresh()
	})
	for _, entry := range []*widget.Entry{form.local, form.bucket, form.region, form.endpoint, form.access, form.secret, form.share, form.user, form.smbPassword, form.domain, form.prefix, form.remoteProfile, form.remoteCA} {
		entry.OnChanged = func(string) { form.invalidateCheck() }
	}
	form.kind.SetSelected(localDestination)
	form.object = container.NewVBox(title(tr("Storage")), optionsRow, inputs)
	if recovering {
		form.prefix.SetPlaceHolder(tr("Original prefix, if separate from the folder or share"))
		form.object.Add(widget.NewForm(formItem(tr("Repository prefix"), form.prefix)))
	}
	form.object.Add(container.NewHBox(form.test))
	form.object.Add(progressTrack(form.wait))
	form.object.Add(form.checkStatus)
	return form
}

func (form *destinationForm) request() app.DesktopSetup {
	request := app.DesktopSetup{Prefix: strings.TrimSpace(form.prefix.Text), Recover: form.recovering}
	switch form.kind.selectedKey() {
	case remoteDestination:
		request.RepositoryType = remoteTypes[form.remoteType.Selected]
		request.RemoteProfile = form.remoteProfile.Text
		if request.RepositoryType == "webdav" {
			request.RemoteCA = form.remoteCA.Text
		}
	case localDestination:
		request.RepositoryType = "local"
		request.LocalPath = form.local.Text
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

func (form *destinationForm) setCheckStatus(message string) {
	form.checkStatus.SetText(message)
	if message == "" {
		form.checkStatus.Hide()
	} else {
		form.checkStatus.Show()
	}
}

func (form *destinationForm) invalidateCheck() {
	form.revision++
	form.setCheckStatus("")
	if form.onChange != nil {
		form.onChange()
	}
}

func (form *destinationForm) stopCheck() {
	form.wait.Hide()
	if form.cancelCheck != nil {
		form.cancelCheck()
		form.cancelCheck = nil
	}
}

func (form *destinationForm) checkAccess(u *desktopUI, request app.DesktopSetup, finished func(bool)) {
	if form.cancelCheck != nil {
		return
	}
	revision := form.revision
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	form.cancelCheck = cancel
	form.test.Disable()
	form.test.SetText(tr("Testing…"))
	form.wait.Show()
	form.setCheckStatus("")
	go func() {
		defer cancel()
		err := app.TestDesktopDestination(ctx, request)
		u.dispatch(func() {
			if form.cancelCheck == nil {
				return // The form was closed while the check was running.
			}
			form.cancelCheck = nil
			form.wait.Hide()
			form.test.SetText(tr("Test destination"))
			form.test.Enable()
			unchanged := revision == form.revision
			switch {
			case !unchanged:
				form.setCheckStatus(tr("Destination settings changed. Test the new settings."))
			case err != nil:
				var invalid app.DesktopDestinationInputError
				if !errors.As(err, &invalid) {
					u.log("Destination test · " + destinationError(request, err))
				}
				form.setCheckStatus(destinationHelp(err))
			case request.RepositoryType == "smb" && !request.Recover:
				form.setCheckStatus(tr("%s can read and write to this SMB folder.", productName))
			default:
				form.setCheckStatus(tr("Destination is reachable and readable."))
			}
			if finished != nil {
				finished(unchanged && err == nil)
			}
		})
	}()
}

type setupWizard struct {
	estimateID       uint64
	stopEstimate     context.CancelFunc
	estimateText     *widget.Label
	estimateButton   *widget.Button
	arrival          entrance
	creating         *motionBar
	ui               *desktopUI
	dialog           *dialog.CustomDialog
	pages            []fyne.CanvasObject
	content          *fyne.Container
	heading, message *widget.Label
	back, next       *widget.Button
	steps            *motionBar
	step             int
	working          bool
	replacement      bool
	planName         string

	sources                                            []string
	folders                                            *fyne.Container
	name, host, phrase, confirm, clock, retention, kit *widget.Entry
	destination                                        *destinationForm
	cipher, cadence                                    *localizedSelect
	automatic, skipLocked                              *widget.Check
	verify, prune                                      *widget.SelectEntry
	summary                                            *widget.Label
}

func (u *desktopUI) startNewPlan() {
	if u.busy || u.wizard != nil || u.recoveryWizard != nil {
		return
	}
	if !u.canCreatePlan() {
		return
	}
	defaultConfig := app.DefaultConfigPath()
	needsSetup, needsRecovery := setupState(defaultConfig)
	planName := ""
	if needsSetup && !app.PlanRemoved(defaultConfig) {
		planName = "default"
	} else if u.overview.Plan != "" && u.overview.Config != "" && u.overview.NeedsSetup && !app.PlanRemoved(u.overview.Config) {
		planName = u.overview.Plan
		needsRecovery = u.overview.NeedsRecovery
	}
	if planName != "" {
		if config, err := app.PlanConfigPath(app.DefaultConfigPath(), planName); err == nil && app.DesktopSetupPending(config) {
			u.actionWithCompletion("Finish plan setup", func() (string, error) { return u.service.ResumeSetup(planName) }, func() { u.showFirstBackup(planName, false, nil) })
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
	w.destination.test.OnTapped = func() { w.checkDestination(false) }
	w.heading, w.message, w.summary = title(""), readout(), readout()
	w.steps = w.ui.bar(false)
	w.steps.plain = true
	w.steps.Show()
	w.creating = w.ui.bar(true)
	w.folders = container.NewVBox(widget.NewLabel(tr("Add at least one folder.")))
	sourcePath := field("")
	sourcePath.SetPlaceHolder(tr("Folder path"))
	addPath := func(path string) {
		if !filepath.IsAbs(path) {
			w.message.SetText(tr("Enter an absolute folder path or choose a folder."))
			return
		}
		w.addFolder(path)
		sourcePath.SetText("")
		w.message.SetText("")
	}
	sourcePath.OnSubmitted = addPath
	add := widget.NewButtonWithIcon(tr("Add folder…"), theme.ContentAddIcon(), func() { w.ui.chooseFolder(w.addFolder) })
	typePath := container.NewBorder(nil, nil, nil, widget.NewButton(tr("Add path"), func() { addPath(sourcePath.Text) }), sourcePath)
	w.estimateText = caption("")
	w.estimateText.Hide()
	w.estimateButton = widget.NewButtonWithIcon(tr("Estimate size"), theme.InfoIcon(), w.estimate)
	w.estimateButton.Disable()
	folders := container.NewVBox(actionRow(add, w.suggestFolders(), w.estimateButton), typePath, w.folders, w.estimateText, widget.NewForm(formItem(tr("Plan name"), w.name)))
	destination := w.destination.object
	if w.replacement {
		kit := widget.NewButton(tr("Choose kit…"), func() { w.ui.chooseFolder(w.kit.SetText) })
		destination.Add(widget.NewForm(formItem(tr("Recovery kit"), container.NewBorder(nil, nil, nil, kit, w.kit))))
	}
	w.cipher = newLocalizedSelect([]string{"AES-256-GCM", "XChaCha20-Poly1305", "Off (no file encryption)"}, nil)
	w.cipher.SetSelected("AES-256-GCM")
	w.phrase.SetPlaceHolder(tr("At least 24 characters"))
	w.confirm.SetPlaceHolder(tr("Repeat the phrase"))
	protection := readout()
	// Keep the form's item list stable while Fyne runs entry validation callbacks.
	cipherField := widget.NewForm(formItem(tr("Encryption"), w.cipher.Select))
	if w.replacement {
		cipherField.Hide()
	}
	protectionFields := widget.NewForm(formItem(tr("Secret phrase"), w.phrase), formItem(tr("Confirm phrase"), w.confirm))
	strength := w.ui.bar(false)
	strength.plain = true
	strengthLabel := caption("")
	meter := container.NewVBox(progressTrack(strength), strengthLabel)
	// Reserve the meter before typing so the automatic backup checkbox
	// stays under the pointer when the strength feedback changes.
	w.phrase.OnChanged = func(phrase string) {
		score, label := phraseFeedback(phrase)
		strength.SetValue(score)
		strengthLabel.SetText(tr(label))
	}
	w.cipher.OnChanged = func(string) {
		if w.requiresPhrase() {
			protectionFields.Show()
			meter.Show()
			strength.Show()
			w.phrase.OnChanged(w.phrase.Text)
			protection.SetText(tr("Your phrase can recover this backup on another computer. Keep the optional recovery kit separately."))
		} else {
			protectionFields.Hide()
			meter.Hide()
			strength.Hide()
			w.phrase.SetText("")
			w.confirm.SetText("")
			protection.SetText(tr("Anyone with access to this destination can read the backup contents and metadata. %s generates a local key to verify integrity.", productName))
		}
		w.message.SetText("")
		protectionFields.Refresh()
	}
	w.cipher.OnChanged(w.cipher.Selected)
	w.automatic = widget.NewCheck(tr("Back up automatically"), nil)
	w.cadence = newLocalizedSelect([]string{"Daily", "Every 6 hours", "Every 12 hours", "Weekly"}, nil)
	w.cadence.SetSelected("Daily")
	toggle := func(enabled bool) {
		if enabled {
			w.cadence.Enable()
		} else {
			w.cadence.Disable()
		}
		if enabled && w.cadence.selectedKey() == "Daily" {
			w.clock.Enable()
		} else {
			w.clock.Disable()
		}
	}
	w.automatic.OnChanged = toggle
	w.cadence.OnChanged = func(string) { toggle(w.automatic.Checked) }
	w.automatic.SetChecked(true)
	advancedFields := container.NewVBox(widget.NewForm(formItem(tr("Computer name"), w.host), formItem(tr("Keep backups for (days)"), w.retention), formItem(tr("Verify"), w.verify), formItem(tr("Clean up"), w.prune)))
	w.skipLocked = widget.NewCheck(tr(skipLockedFilesLabel), nil)
	w.skipLocked.SetChecked(true)
	if runtime.GOOS == "windows" {
		advancedFields.Add(w.skipLocked)
	}
	advanced := widget.NewAccordion(widget.NewAccordionItem(tr("Advanced settings"), advancedFields))
	w.pages = []fyne.CanvasObject{
		folders, destination,
		container.NewVBox(w.summary, cipherField, protectionFields, meter, protection, widget.NewSeparator(), w.automatic,
			widget.NewForm(formItem(tr("Frequency"), w.cadence.Select), formItem(tr("Daily at"), w.clock)), advanced),
	}
	w.content = container.NewStack(w.pages...)
	w.back = widget.NewButton(tr("Back"), func() { w.render(w.step - 1) })
	w.next = widget.NewButton(tr("Continue"), w.advance)
	w.next.Importance = widget.HighImportance
	heading := tr("Create a backup plan")
	if w.replacement {
		heading = tr("Reconnect existing plan")
	}
	w.dialog = dialog.NewCustomWithoutButtons(heading, container.NewBorder(container.NewVBox(w.heading, progressTrack(w.steps, w.creating)),
		w.message, nil, nil, container.NewVScroll(inset(w.arrival.wrap(w.content), 4, 3))), w.ui.window)
	w.dialog.SetButtons([]fyne.CanvasObject{widget.NewButton(tr("Cancel"), w.dialog.Hide), w.back, w.next})
	w.dialog.SetOnClosed(func() {
		w.cancelEstimate()
		w.destination.stopCheck()
		w.creating.Hide()
		w.steps.Hide()
		strength.Hide()
		if w.ui.wizard == w {
			w.ui.wizard = nil
		}
		w.clearSecrets()
	})
	size := w.ui.window.Canvas().Size()
	w.dialog.Resize(fyne.NewSize(min(size.Width-44, 670), min(size.Height-50, 580)))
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

func (w *setupWizard) cancelEstimate() {
	w.estimateID++
	if w.stopEstimate != nil {
		w.stopEstimate()
		w.stopEstimate = nil
	}
	w.estimateButton.SetText(tr("Estimate size"))
	w.estimateText.Hide()
}
func (w *setupWizard) estimate() {
	if w.stopEstimate != nil {
		w.cancelEstimate()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.stopEstimate = cancel
	w.estimateID++
	request := w.estimateID
	sources := append([]string(nil), w.sources...)
	w.estimateButton.SetText(tr("Cancel"))
	w.estimateText.SetText(tr("Checking folders…"))
	w.estimateText.Show()
	go func() {
		defer cancel()
		files, size, omitted, err := app.EstimateDesktopSources(ctx, sources)
		w.ui.dispatch(func() {
			if request != w.estimateID || w.ui.wizard != w {
				return
			}
			w.stopEstimate = nil
			w.estimateButton.SetText(tr("Estimate size"))
			if err != nil {
				w.estimateText.SetText(tr("Estimate unavailable") + " · " + err.Error())
				return
			}
			text := countLabel(files, "file") + " · " + displayBytes(size) + " · " + tr("Before compression and deduplication")
			if omitted > 0 {
				text += "\n" + tr("Omitted files") + " · " + fmt.Sprint(omitted)
			}
			w.estimateText.SetText(text)
		})
	}()
}

func (w *setupWizard) renderFolders() {
	w.cancelEstimate()
	if len(w.sources) > 0 {
		w.estimateButton.Enable()
	} else {
		w.estimateButton.Disable()
	}
	w.folders.Objects = nil
	for index, path := range w.sources {
		caption := readout()
		caption.SetText(path)
		remove := widget.NewButton(tr("Remove"), func() {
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
	if step != 0 {
		w.cancelEstimate()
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
	w.heading.SetText([]string{tr("1 of 3 · Folders"), tr("2 of 3 · Destination"), tr("3 of 3 · Protection and schedule")}[step])
	w.arrival.play(w.ui)
	w.steps.SetValue(float64(step+1) / float64(len(w.pages)))
	w.message.SetText("")
	w.next.SetText(tr("Continue"))
	if step == 0 {
		w.back.Disable()
		w.destination.invalidateCheck()
	} else {
		w.back.Enable()
	}
	if step == 2 {
		if w.replacement {
			w.next.SetText(tr("Reconnect plan"))
		} else {
			w.next.SetText(tr("Create plan"))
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
			w.message.SetText(tr("Add a folder and enter a plan name."))
			return
		}
		w.render(1)
	case 1:
		w.checkDestination(true)
	case 2:
		w.submit()
	}
}

func (w *setupWizard) checkDestination(advance bool) {
	if w.working {
		return
	}
	request := w.destination.request()
	request.Sources = append([]string(nil), w.sources...)
	if advance && w.replacement {
		if !filepath.IsAbs(w.kit.Text) {
			w.message.SetText(tr("Choose the original recovery kit folder."))
			return
		}
		if request.Prefix == "" && request.RepositoryType != "smb" {
			w.message.SetText(tr("Enter the original repository prefix."))
			return
		}
	}
	w.message.SetText("")
	w.working = true
	w.next.Disable()
	w.back.Disable()
	w.destination.checkAccess(w.ui, request, func(ok bool) {
		w.working = false
		w.next.Enable()
		w.back.Enable()
		if ok && advance {
			w.render(2)
		}
	})
}

func destinationHelp(err error) string {
	var invalid app.DesktopDestinationInputError
	if errors.As(err, &invalid) {
		return invalid.Error()
	}
	switch {
	case errors.Is(err, store.ErrSMBHostNotFound):
		return tr("Windows or macOS could not resolve the SMB server name. Check the network, or use the NAS's fully qualified name or stable IP address.")
	case errors.Is(err, store.ErrSMBLogon):
		return `The SMB server rejected the sign-in. Check the server username and password. Use DOMAIN\username if the account requires a domain.`
	case errors.Is(err, store.ErrSMBShareNotFound):
		return tr("The server could not find this SMB share. Check the share name in the path.")
	case errors.Is(err, store.ErrSMBWrite):
		return tr("This SMB folder did not accept writing and deleting backup data. Check the account's permissions or choose another folder.")
	}
	var apiError interface{ ErrorCode() string }
	if errors.As(err, &apiError) {
		switch apiError.ErrorCode() {
		case "SignatureDoesNotMatch", "InvalidAccessKeyId", "AccessDenied", "ExpiredToken", "InvalidToken", "InvalidTokenId":
			return tr("S3 refused access. Check the access keys, region and bucket permissions.")
		case "NoSuchBucket", "NotFound":
			return tr("S3 could not find this bucket. Check the bucket name and endpoint.")
		case "AuthorizationHeaderMalformed", "PermanentRedirect", "IncorrectEndpoint":
			return tr("This bucket uses a different region or endpoint. Check the destination settings.")
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return tr("The destination folder does not exist. Choose an existing folder.")
	}
	if errors.Is(err, os.ErrPermission) {
		return tr("Access was denied. Check the destination permissions.")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return tr("The destination did not respond. Check the connection and try again.")
	}
	return tr("Could not access the destination. Check the settings and see Activity for details.")
}

func destinationError(request app.DesktopSetup, err error) string {
	if errors.Is(err, privatefile.ErrProfileApproval) {
		return tr("Open the installed CRDF Sovrel app as administrator to create a backup plan.")
	}
	message := err.Error()
	for _, secret := range []string{request.AccessKeyID, request.SecretAccessKey, request.SMBPassword, request.Phrase} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	return message
}

func (w *setupWizard) requiresPhrase() bool {
	return w.replacement || encryptionMode(w.cipher.selectedKey()) != vault.EncryptionOff
}

func (w *setupWizard) submit() {
	requiresPhrase := w.requiresPhrase()
	if requiresPhrase && (vault.ValidatePassphrase([]byte(w.phrase.Text)) != nil || w.phrase.Text != w.confirm.Text) {
		w.message.SetText(tr("Enter the same secret phrase twice. Use at least 24 characters."))
		return
	}
	days, err := strconv.Atoi(strings.TrimSpace(w.retention.Text))
	if err != nil || days < 1 || days > 36500 {
		w.message.SetText(tr("Choose retention between 1 and 36500 days."))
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
		request.PlanName = availablePlanName(request.DisplayName, plans, app.DefaultConfigPath())
	}
	request.Host, request.Sources = strings.TrimSpace(w.host.Text), append([]string(nil), w.sources...)
	request.Recover, request.RecoveryKit = w.replacement, w.kit.Text
	request.Encryption = encryptionMode(w.cipher.selectedKey())
	if requiresPhrase {
		request.Phrase = w.phrase.Text
	}
	request.BackupInterval, request.BackupTime = "off", w.clock.Text
	if runtime.GOOS == "windows" {
		skipLocked := w.skipLocked.Checked
		request.SkipLockedFiles = &skipLocked
	}
	request.VerifyInterval, request.PruneInterval, request.RetentionDays = scheduleValue(w.verify.Text), scheduleValue(w.prune.Text), days
	automatic := w.automatic.Checked
	if automatic {
		request.BackupInterval = map[string]string{"Daily": "daily", "Every 6 hours": "6h", "Every 12 hours": "12h", "Weekly": "7d"}[w.cadence.selectedKey()]
	}
	w.working = true
	w.next.Disable()
	w.back.Disable()
	w.steps.Hide()
	w.creating.Show()
	w.message.SetText(tr("Creating the backup plan…"))
	go func() {
		result, err := w.ui.service.Setup(request)
		request.Phrase, request.SecretAccessKey, request.SMBPassword = "", "", ""
		var scheduleError error
		if err == nil && (automatic || scheduled(request.VerifyInterval, request.PruneInterval)) {
			config, pathErr := app.PlanConfigPath(app.DefaultConfigPath(), request.PlanName)
			if pathErr != nil {
				scheduleError = pathErr
			} else {
				w.ui.dispatch(func() {
					w.message.SetText(tr("Waiting for the background agent…"))
				})
				scheduleError = w.ui.ensureAgent(config)
			}
		}
		w.ui.dispatch(func() {
			w.working = false
			w.creating.Hide()
			if w.ui.wizard == w {
				w.steps.Show()
			}
			if err != nil {
				if w.ui.wizard == w {
					w.next.Enable()
					w.back.Enable()
					w.message.SetText(destinationError(w.destination.request(), err))
					if config, pathErr := app.PlanConfigPath(app.DefaultConfigPath(), request.PlanName); pathErr == nil && app.DesktopSetupPending(config) {
						w.next.SetText(tr("Retry setup"))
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
			// A scheduling failure must never hide recovery instructions or
			// prevent the first manual backup of an initialized repository.
			w.ui.showFirstBackup(request.PlanName, request.Recover, scheduleError)
		})
	}()
}

type desktopSessionError struct{}

func (desktopSessionError) Error() string {
	return tr("The Linux user service is unavailable. Sign out and back in, then start the background agent from Plans.")
}

func (u *desktopUI) showFirstBackup(plan string, reconnected bool, scheduleError error) {
	text := readout()
	kit, _ := app.DesktopRecoveryKit(plan)
	if reconnected {
		text.SetText(tr("Your existing restore points are available."))
	} else {
		prompt := tr("Would you like to save a recovery kit as another way to restore? A kit is ready on this computer. Keep a copy somewhere else.")
		config, err := app.PlanConfigPath(app.DefaultConfigPath(), plan)
		if err == nil {
			state, stateErr := app.ReadDesktopPlan(config)
			if stateErr == nil && state.Encryption == vault.EncryptionOff {
				prompt = tr("This plan has no recovery phrase. Save the recovery kit somewhere else; you will need it if this computer is lost.")
			}
		}
		text.SetText(prompt)
	}
	var ready *dialog.CustomDialog
	actions := container.NewHBox()
	if kit != "" && !reconnected {
		actions.Add(widget.NewButton(tr("Open recovery kit"), func() { u.openFolder(kit) }))
	}
	start := widget.NewButton(tr("Back up now"), func() { ready.Hide(); u.startBackup() })
	start.Importance = widget.HighImportance
	actions.Add(start)
	closeLabel := tr("Not now")
	if reconnected {
		closeLabel = tr("Done")
	}
	body := container.NewVBox(text)
	height := float32(250)
	if scheduleError != nil {
		u.log(tr("Enable automatic backups") + " · " + scheduleError.Error())
		warning := readout()
		warning.Importance = widget.WarningImportance
		warning.SetText(tr("Automatic backups are not confirmed. You can back up now and check the agent in Plans."))
		var sessionErr desktopSessionError
		if errors.As(scheduleError, &sessionErr) {
			warning.SetText(sessionErr.Error())
		}
		body.Add(warning)
		height = 340
	}
	ready = dialog.NewCustom(tr("Backup plan ready"), closeLabel, container.NewBorder(nil, actions, nil, nil, container.NewVScroll(body)), u.window)
	size := u.window.Canvas().Size()
	ready.Resize(fyne.NewSize(min(size.Width-44, 560), min(size.Height-50, height)))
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

func availablePlanName(label string, plans []app.Plan, defaultConfig string) string {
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
	for n := 2; ; n++ {
		config, _ := app.PlanConfigPath(defaultConfig, candidate)
		if !taken[candidate] && !app.PlanRemoved(config) {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
}

// A local heuristic only. No phrase or derived score is persisted.
func phraseFeedback(phrase string) (float64, string) {
	distinct := map[rune]bool{}
	n := 0
	for _, ch := range phrase {
		distinct[ch] = true
		n++
	}
	switch {
	case n < 24:
		return .4 * float64(n) / 24, "At least 24 characters"
	case len(distinct) < 10:
		return .42, "Avoid repeated characters"
	case n < 32:
		return .7, "Try a longer phrase"
	default:
		return 1, "Length and variety look good"
	}
}
