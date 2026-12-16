package main

import (
	"context"
	"errors"
	"sovrel.local/sovrel/internal/model"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
)

var errRecoveryKeyring = errors.New("system credential storage unavailable")

type recoveryCredentials interface {
	load(context.Context, string) (string, error)
	save(context.Context, string, string) error
	forget(context.Context, string) error
}
type systemCredentials struct{}

func (w *recoveryWizard) keyringControls(changed func()) fyne.CanvasObject {
	if w.credentials == nil {
		w.credentials = nativeCredentials()
	}
	w.remember = widget.NewCheck(tr("Save the phrase in this account’s keyring"), func(bool) { changed() })
	w.useSaved = widget.NewButton(tr("Use saved phrase"), func() { w.unlockWithSaved(true) })
	w.forget = widget.NewButton(tr("Forget saved phrase"), func() {
		id := w.recoveryID
		if w.cancel != nil || id == "" || w.ui.privacy.locked {
			return
		}
		showConfirmation(tr("Forget saved phrase"), tr("Keep a separate copy before removing the saved phrase from this device."), func(ok bool) {
			if !ok || w.ui.recoveryWizard != w || w.recoveryID != id || w.cancel != nil || w.ui.privacy.locked {
				return
			}
			w.remember.SetChecked(false)
			w.run(w.form.request(), time.Minute, "Forget saved phrase", func(ctx context.Context) ([]model.Snapshot, error) {
				if w.credentials.forget(ctx, id) != nil {
					return nil, errRecoveryKeyring
				}
				return nil, nil
			}, func([]model.Snapshot) { w.message.SetText(tr("Saved phrase removed.")) })
		}, w.ui.window)
	})
	buttons := container.NewVBox(w.remember, container.NewHBox(w.useSaved, w.forget))
	if w.credentials == nil {
		buttons.Hide()
	}
	return buttons
}
