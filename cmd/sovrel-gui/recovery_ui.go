package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/vault"
)

type recoveryWizard struct {
	credentials                   recoveryCredentials
	recoveryID                    string
	remember                      *widget.Check
	useSaved, forget              *widget.Button
	arrival                       entrance
	ui                            *desktopUI
	dialog                        *dialog.CustomDialog
	form                          *destinationForm
	kit, key, fingerprint, phrase *widget.Entry
	separate, useKit              *widget.Check
	back, next                    *widget.Button
	locations                     *widget.Select
	heading, message, methodHelp  *widget.Label
	progress                      *motionBar
	pages                         [2]fyne.CanvasObject
	content                       *fyne.Container
	step                          int
	checked                       bool
	kitRevision                   uint64
	cancel                        context.CancelFunc
}

func (u *desktopUI) startOfflineRecovery() {
	if u.busy || u.wizard != nil || u.recoveryWizard != nil {
		return
	}
	w := &recoveryWizard{ui: u}
	u.recoveryWizard = w
	w.build(u.restore.recovery)
	w.dialog.Show()
}

func (w *recoveryWizard) build(prior *app.DesktopSetup) {
	w.form = w.ui.storageForm(true, true)
	w.form.test.SetText(tr("Test backup location"))
	w.form.test.OnTapped = func() { w.checkSource(false) }
	w.form.local.SetPlaceHolder(tr("Folder containing the existing %s backup", productName))
	w.form.prefix.SetPlaceHolder(tr("Optional. Enter the original prefix if one was used."))
	w.kit, w.key, w.fingerprint, w.phrase = field(""), field(""), field(""), password()
	w.phrase.SetPlaceHolder(tr("Secret phrase used when this backup was created"))
	w.kit.SetPlaceHolder(tr("Folder containing private.json and fingerprint.txt"))
	w.key.SetPlaceHolder(tr("Path to the original private key file"))
	w.fingerprint.SetPlaceHolder(tr("64-character repository fingerprint"))
	w.heading, w.message = title(""), readout()
	w.progress = w.ui.bar(true)
	w.progress.Hide()
	w.locations = widget.NewSelect(nil, func(prefix string) {
		if prefix != "" {
			w.form.prefix.SetText(prefix)
		}
	})
	w.locations.PlaceHolder = tr("Choose a backup folder")
	w.locations.Hide()
	w.form.onChange = func() {
		w.locations.Hide()
		w.checked = false
		w.recoveryID = ""
		if w.remember != nil {
			w.remember.SetChecked(false)
			w.phrase.SetText("")
		}
		if w.cancel == nil {
			w.message.SetText("")
		}
	}
	kitChanged := func() {
		w.kitRevision++
		if w.cancel == nil {
			w.message.SetText("")
		}
	}
	for _, entry := range []*widget.Entry{w.kit, w.key, w.fingerprint, w.phrase} {
		entry.OnChanged = func(string) { kitChanged() }
	}
	choose := widget.NewButton(tr("Choose folder…"), func() { w.ui.chooseFolder(w.kit.SetText) })
	chooseKey := widget.NewButton(tr("Choose file…"), w.chooseKey)
	kitForm := widget.NewForm(formItem(tr("Recovery kit"), container.NewBorder(nil, nil, nil, choose, w.kit)))
	keyForm := widget.NewForm(formItem(tr("Private key"), container.NewBorder(nil, nil, nil, chooseKey, w.key)), formItem(tr("Fingerprint"), w.fingerprint))
	keyForm.Hide()
	kitForm.Hide()
	phraseForm := container.NewVBox(widget.NewForm(formItem(tr("Secret phrase"), w.phrase)), w.keyringControls(kitChanged))
	w.separate = widget.NewCheck(tr("Use a separate private key and fingerprint"), func(separate bool) {
		if separate {
			kitForm.Hide()
			keyForm.Show()
		} else {
			keyForm.Hide()
			kitForm.Show()
		}
		kitChanged()
	})
	w.separate.Hide()
	w.useKit = widget.NewCheck(tr("Use the recovery kit instead"), func(useKit bool) {
		if useKit {
			phraseForm.Hide()
			w.separate.Show()
			if w.separate.Checked {
				keyForm.Show()
			} else {
				kitForm.Show()
			}
		} else {
			kitForm.Hide()
			keyForm.Hide()
			w.separate.Hide()
			phraseForm.Show()
		}
		kitChanged()
	})
	if prior != nil {
		w.prefill(*prior)
	}
	locationHelp, kitHelp := readout(), readout()
	locationHelp.SetText(tr("Choose where the backup is stored. %s will open it with read-only access.", productName))
	kitHelp.SetText(tr("Choose the original secret phrase or the recovery kit. You only need one."))
	openWarning := readout()
	openWarning.SetText(tr("Opening the backup only lists its restore points. No files are restored until you choose a destination and confirm."))
	w.methodHelp = kitHelp
	w.pages = [2]fyne.CanvasObject{
		container.NewVBox(locationHelp, w.locations, w.form.object),
		container.NewVBox(title(tr("How would you like to unlock this backup?")), kitHelp, phraseForm, w.useKit, kitForm, w.separate, keyForm, widget.NewSeparator(), openWarning),
	}
	w.content = container.NewStack(w.pages[:]...)
	w.back = widget.NewButton(tr("Back"), func() { w.showStep(0) })
	w.next = widget.NewButton(tr("Continue"), func() {
		if w.step == 0 {
			w.checkSource(true)
		} else {
			w.unlock()
		}
	})
	w.next.Importance = widget.HighImportance
	footer := container.NewVBox(w.progress, w.message)
	w.dialog = dialog.NewCustomWithoutButtons(tr("Restore from an existing backup"),
		container.NewBorder(w.heading, footer, nil, nil, container.NewVScroll(w.arrival.wrap(w.content))), w.ui.window)
	w.dialog.SetButtons([]fyne.CanvasObject{widget.NewButton(tr("Cancel"), w.dialog.Hide), w.back, w.next})
	w.dialog.SetOnClosed(func() {
		if w.cancel != nil {
			w.cancel()
		}
		w.progress.Stop()
		w.form.clearSecrets()
		w.form.access.SetText("")
		w.fingerprint.SetText("")
		w.phrase.SetText("")
		w.ui.recoveryWizard = nil
	})
	size := w.ui.window.Canvas().Size()
	w.dialog.Resize(fyne.NewSize(min(size.Width-44, 660), min(size.Height-50, 545)))
	w.showStep(0)
}

func (w *recoveryWizard) prefill(prior app.DesktopSetup) {
	w.kit.SetText(prior.RecoveryKit)
	w.key.SetText(prior.RecoveryPrivateKey)
	w.fingerprint.SetText(prior.RecoveryFingerprint)
	w.separate.SetChecked(prior.RecoveryPrivateKey != "")
	w.useKit.SetChecked(prior.RecoveryKit != "" || prior.RecoveryPrivateKey != "")
	w.form.prefix.SetText(prior.Prefix)
	switch prior.RepositoryType {
	case "sftp", "webdav", "drive", "onedrive", "b2":
		w.form.kind.SetSelected(remoteDestination)
		for name, id := range remoteTypes {
			if id == prior.RepositoryType {
				w.form.remoteType.SetSelected(name)
			}
		}
		w.form.remoteProfile.SetText(prior.RemoteProfile)
		w.form.remoteCA.SetText(prior.RemoteCA)
	case "s3":
		w.form.kind.SetSelected(s3Destination)
		w.form.bucket.SetText(prior.Bucket)
		w.form.region.SetText(prior.Region)
		w.form.endpoint.SetText(prior.Endpoint)
		w.form.access.SetText(prior.AccessKeyID)
		w.form.secret.SetText(prior.SecretAccessKey)
	case "smb":
		w.form.kind.SetSelected(smbDestination)
		w.form.share.SetText(prior.SMBShare)
		w.form.user.SetText(prior.SMBUser)
		w.form.smbPassword.SetText(prior.SMBPassword)
		w.form.domain.SetText(prior.SMBDomain)
	default:
		w.form.local.SetText(prior.LocalPath)
	}
}

func (w *recoveryWizard) chooseKey() {
	chooser := dialog.NewFileOpen(func(file fyne.URIReadCloser, err error) {
		if err != nil {
			w.message.SetText(tr("Could not open that key file. Check its location and permissions."))
		} else if file != nil {
			defer file.Close()
			w.key.SetText(file.URI().Path())
		}
	}, w.ui.window)
	chooser.SetTitleText(tr("Choose file…"))
	chooser.SetConfirmText(tr("Open"))
	chooser.SetDismissText(tr("Cancel"))
	chooser.Show()
}

func (w *recoveryWizard) showStep(step int) {
	w.step = step
	w.pages[1-step].Hide()
	w.pages[step].Show()
	w.arrival.play(w.ui)
	w.content.Refresh()
	w.message.SetText("")
	if step == 0 {
		w.heading.SetText(tr("1 of 2 · Backup location"))
		w.back.Disable()
		w.next.SetText(tr("Continue"))
	} else {
		w.heading.SetText(tr("2 of 2 · Unlock backup"))
		w.back.Enable()
		w.next.SetText(tr("Open backup"))
	}
}

func (w *recoveryWizard) checkSource(advance bool) {
	if w.cancel != nil {
		return
	}
	if advance && w.checked {
		w.showStep(1)
		return
	}
	w.checked = false
	request := w.form.request()
	var id string
	var phraseCheckError error
	var prefixes []string
	w.run(request, 20*time.Second, tr("Checking the backup location…"), func(ctx context.Context) ([]model.Snapshot, error) {
		var err error
		prefixes, err = app.RecoveryPrefixes(ctx, request)
		if err != nil || len(prefixes) != 1 {
			return nil, err
		}
		resolved := request
		resolved.Prefix = prefixes[0]
		id, phraseCheckError = app.DesktopPhraseRecoveryID(ctx, resolved)
		return nil, nil
	}, func([]model.Snapshot) {
		if len(prefixes) > 1 {
			w.locations.ClearSelected()
			w.locations.SetOptions(prefixes)
			w.locations.Show()
			w.message.SetText(tr("Several backups found. Choose a folder to continue."))
			return
		}
		if request.Prefix != prefixes[0] {
			w.form.prefix.SetText(prefixes[0])
		}
		w.checked = true
		w.recoveryID = id
		phraseAvailable := id != ""
		w.useKit.SetChecked(!phraseAvailable)
		if phraseAvailable {
			w.useKit.Enable()
			w.methodHelp.SetText(tr("Choose the original secret phrase or the recovery kit. You only need one."))
		} else {
			w.useKit.Disable()
			w.methodHelp.SetText(tr("This backup needs its recovery kit. Phrase recovery was not enabled when it was created."))
		}
		if phraseCheckError != nil {
			w.methodHelp.SetText(tr("Phrase recovery could not be checked. Use the recovery kit and see Activity."))
			w.ui.log("Backup recovery · phrase method unavailable: " + destinationError(request, phraseCheckError))
		}
		if advance {
			w.showStep(1)
		} else {
			if phraseAvailable {
				w.message.SetText(tr("%s backup found. Continue with your secret phrase or recovery kit.", productName))
			} else {
				w.message.SetText(tr("%s backup found. Continue with the recovery kit.", productName))
			}
		}
	})
}

func (w *recoveryWizard) unlock() { w.unlockWithSaved(false) }

func (w *recoveryWizard) unlockWithSaved(saved bool) {
	if w.cancel != nil || !w.checked || w.step != 1 {
		return
	}
	id := w.recoveryID
	if saved && (w.useKit.Checked || id == "" || w.credentials == nil) {
		return
	}
	remember := !saved && !w.useKit.Checked && w.remember.Checked && id != "" && w.credentials != nil
	request := w.form.request()
	if !w.useKit.Checked {
		request.Phrase = w.phrase.Text
		if !saved && vault.ValidatePassphrase([]byte(request.Phrase)) != nil {
			w.message.SetText(tr("Enter the original secret phrase (at least 24 characters)."))
			return
		}
	} else if w.separate.Checked {
		request.RecoveryPrivateKey = w.key.Text
		request.RecoveryFingerprint = strings.TrimSpace(w.fingerprint.Text)
		if !filepath.IsAbs(request.RecoveryPrivateKey) {
			w.message.SetText(tr("Choose the original recovery private key file."))
			return
		}
	} else {
		request.RecoveryKit = w.kit.Text
		if !filepath.IsAbs(request.RecoveryKit) {
			w.message.SetText(tr("Choose the folder containing private.json and fingerprint.txt."))
			return
		}
	}
	var session app.DesktopHistory
	var storeFailed bool
	w.run(request, 2*time.Minute, tr("Unlocking the backup and loading restore points…"), func(ctx context.Context) ([]model.Snapshot, error) {
		var points []model.Snapshot
		var err error
		candidate := request
		if saved {
			candidate.Phrase, err = w.credentials.load(ctx, id)
			if err != nil || candidate.Phrase == "" {
				return nil, errRecoveryKeyring
			}
		}
		session, points, err = app.OpenDesktopRecoverySession(ctx, candidate)
		if err == nil && id != "" && candidate.Phrase != "" && session.UnlockedVault.RecoveryID() != id {
			return nil, vault.ErrRecoveryMismatch
		}
		if err == nil && remember && ctx.Err() == nil && len(points) != 0 {
			storeFailed = w.credentials.save(ctx, id, candidate.Phrase) != nil
		}
		return points, err
	}, func(points []model.Snapshot) {
		if len(points) == 0 {
			w.message.SetText(tr("The backup opened successfully. No restore points are available at this location yet."))
			return
		}
		request.Phrase = ""
		w.phrase.SetText("")
		w.dialog.Hide()
		w.ui.restore.openBackup(request, session, points)
		if storeFailed {
			dialog.ShowInformation(tr("Open backup"), tr("Backup opened. The system could not save the phrase."), w.ui.window)
		}
	})
}

func (w *recoveryWizard) run(request app.DesktopSetup, timeout time.Duration, message string,
	check func(context.Context) ([]model.Snapshot, error), success func([]model.Snapshot)) {
	if w.cancel != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	w.cancel = cancel
	locationRevision, kitRevision := w.form.revision, w.kitRevision
	w.next.Disable()
	w.back.Disable()
	w.form.test.Disable()
	w.message.SetText(message)
	w.progress.Show()
	w.progress.Start()
	go func() {
		defer cancel()
		points, err := check(ctx)
		w.ui.dispatch(func() {
			if w.ui.recoveryWizard != w {
				return
			}
			w.cancel = nil
			w.progress.Stop()
			w.progress.Hide()
			w.next.Enable()
			w.form.test.Enable()
			if w.step == 1 {
				w.back.Enable()
			}
			if locationRevision != w.form.revision || kitRevision != w.kitRevision {
				w.message.SetText(tr("The settings changed during the check. Try again with the current settings."))
				return
			}
			if err != nil {
				w.message.SetText(recoveryHelp(err, w.step == 1))
				var invalid app.DesktopDestinationInputError
				if !errors.As(err, &invalid) {
					w.ui.log("Backup recovery · " + destinationError(request, err))
				}
				return
			}
			success(points)
		})
	}()
}

func recoveryHelp(err error, unlocking bool) string {
	switch {
	case errors.Is(err, app.ErrTooManyRecoveryFolders):
		return tr("Too many folders. Choose the exact backup folder.")
	case errors.Is(err, app.ErrDesktopRecoveryNotFound):
		return tr("No %s backup was found here. Check the folder, share, bucket or original prefix.", productName)
	case errors.Is(err, vault.ErrRecoveryEnvelope):
		return tr("The backup header is damaged or unsupported. Check that you selected the original backup location.")
	case errors.Is(err, app.ErrDesktopRecoveryKit):
		return tr("Could not read fingerprint.txt. Choose the recovery kit folder that contains it.")
	case errors.Is(err, errRecoveryKeyring):
		return tr("Saved phrase unavailable. Enter the original phrase.")
	case errors.Is(err, vault.ErrPhraseRecoveryUnavailable):
		return tr("This backup needs its recovery kit. Phrase recovery was not enabled when it was created.")
	case errors.Is(err, vault.ErrRecoveryPrivateKey) && errors.Is(err, os.ErrNotExist):
		return tr("Could not find the private key. Choose the original private key or the recovery kit folder containing private.json.")
	case errors.Is(err, vault.ErrRecoveryPrivateKey):
		return tr("Could not read the recovery private key. Check that it is the original key and that your account can read it securely. See Activity for details.")
	case errors.Is(err, vault.ErrRecoveryFingerprint):
		return tr("Use the original fingerprint. It must contain 64 hexadecimal characters.")
	case errors.Is(err, vault.ErrRecoveryMismatch):
		return tr("The phrase or recovery kit does not match this backup. Check the original credentials.")
	case unlocking && errors.Is(err, context.DeadlineExceeded):
		return tr("Reading the restore points timed out. Check the connection and try again.")
	case unlocking && errors.Is(err, os.ErrNotExist):
		return tr("A restore point refers to missing backup data. Check the backup location and see Activity for details.")
	default:
		return destinationHelp(err)
	}
}
