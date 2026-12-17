//go:build windows

package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/update"
)

func (u *desktopUI) canCreatePlan() bool {
	err := app.CheckDesktopSetupAccess()
	if err == nil {
		return true
	}
	if !errors.Is(err, privatefile.ErrProfileApproval) {
		u.message(tr("Create a backup plan"), err)
		return false
	}
	// A readable legacy plan can still be restored without UAC. Only a
	// request to edit the system profile should take the user out of that mode.
	prompt := tr("Windows needs administrator approval before you can create a backup plan.")
	if errors.Is(app.ValidateWindowsDesktopProfile(), app.ErrWindowsProfileACL) {
		prompt = tr("This older Windows profile must be secured before adding a plan. Open the administrator review?")
	}
	label := readout()
	label.SetText(prompt)
	d := dialog.NewCustomConfirm(tr("Create a backup plan"), tr("Continue"), tr("Cancel"), label, func(ok bool) {
		if !ok {
			return
		}
		if err := openWindowsPlanEditor(); err != nil {
			u.message(tr("Create a backup plan"), err)
		}
	}, u.window)
	d.Resize(fyne.NewSize(480, 195))
	d.Show()
	return false
}

// Only the fixed, installed GUI is eligible. Never pass the source, secrets,
// a configuration path or caller-supplied command line across UAC.
func openWindowsPlanEditor() error {
	targets, err := update.TrustedWindowsDesktopTargets()
	if err != nil {
		return errors.New(tr("Repair the CRDF Sovrel installation before editing system plans."))
	}
	process, err := startElevatedProgram(targets.GUI, []string{"--new-plan"}, windows.SW_SHOWNORMAL)
	if errors.Is(err, context.Canceled) {
		return errors.New(tr("Administrator approval was cancelled."))
	}
	if err != nil {
		return errors.New(tr("Open the installed CRDF Sovrel app as administrator to create a backup plan."))
	}
	windows.CloseHandle(process)
	return nil
}

// An elevated process must never load the normal desktop (monitors,
// automatic updates, backups) with a legacy user-writable configuration.
// This window only offers the existing explicit migration, with no automatic
// task removal, reboot or approval of the reviewed plans.
func reviewWindowsProfile() error {
	targets, err := update.TrustedWindowsDesktopTargets()
	if err != nil {
		showDesktopAccessError("Repair the CRDF Sovrel installation before editing system plans.")
		return err
	}
	a := fyneapp.NewWithID("fr.crdf.sovrel")
	desktopMessages, _ = loadDesktopMessages(selectedDesktopLanguage(a.Preferences()).code)
	a.Settings().SetTheme(sovrelTheme{})
	a.SetIcon(fyne.NewStaticResource("sovrel.png", appIcon()))
	w := a.NewWindow(productName)
	w.SetContent(profileReviewContent(w, fyne.Do, func() (string, error) {
		if err := app.ValidateWindowsDesktopProfile(); !errors.Is(err, app.ErrWindowsProfileACL) {
			return "", errors.New(tr("The profile changed. Close and reopen CRDF Sovrel."))
		}
		pair, err := update.TrustedWindowsDesktopTargets()
		if err != nil || pair != targets {
			return "", errors.New(tr("Repair the CRDF Sovrel installation before editing system plans."))
		}
		data, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
		if err != nil {
			return "", err
		}
		cmd := exec.Command(pair.CLI, "--config", filepath.Join(data, "Sovrel", "config.yaml"), "agent", "secure")
		cmd.Dir = filepath.Dir(pair.CLI)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}))
	w.Resize(fyne.NewSize(710, 470))
	w.ShowAndRun()
	return nil
}

func profileReviewContent(w fyne.Window, dispatch func(func()), secure func() (string, error)) fyne.CanvasObject {
	status := readout()
	status.SetText(tr("Only administrators will be able to edit these plans. Wait for any backup to finish and disable the old agent first. Windows must be restarted afterwards."))
	report := readout()
	report.SetText(`PowerShell
& "$env:ProgramFiles\Sovrel\sovrel.exe" agent disable`)
	closeButton := widget.NewButton(tr("Close"), w.Close)
	approve := widget.NewButton(tr("Secure profile"), nil)
	approve.Importance = widget.HighImportance
	approve.OnTapped = func() {
		approve.Disable()
		closeButton.Disable()
		w.SetCloseIntercept(func() {})
		report.SetText("")
		status.SetText(tr("Securing the Windows profile…"))
		go func() {
			output, err := secure()
			dispatch(func() {
				w.SetCloseIntercept(nil)
				closeButton.Enable()
				approve.Hide()
				if err != nil {
					status.SetText(tr("Profile migration failed. Check the details before trying again."))
					if output == "" {
						output = err.Error()
					}
				} else {
					output += "\n\n" + `PowerShell
& "$env:ProgramFiles\Sovrel\sovrel.exe" agent enable --user root`
					status.SetText(tr("Review all sources and destinations below. Restart Windows. Only if you recognize every plan, run sovrel agent enable --user root as administrator."))
				}
				report.SetText(output)
			})
		}()
	}
	return container.NewPadded(container.NewBorder(container.NewVBox(headline(tr("Secure profile")), status, widget.NewSeparator()),
		container.NewHBox(closeButton, approve), nil, nil, container.NewVScroll(report)))
}
