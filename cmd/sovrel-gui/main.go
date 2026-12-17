package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/driver/desktop"
	sovrelapp "sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
)

// Fyne creates its own subdirectories, but expects the XDG cache root to
// exist already. Minimal Linux profiles can start without even ~/.cache.
func prepareDesktopCache() error {
	dir, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("desktop cache path must be absolute")
	}
	return os.MkdirAll(dir, 0700)
}

func main() {
	if handled, err := runDesktopUpdateMode(os.Args[1:]); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(sovrelapp.Version)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--remove-personal-data" {
		if err := removePersonalData(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("Removed this user's Sovrel configuration, keys, vault and recovery kit.")
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--agent" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := sovrelapp.Run(ctx, []string{"--config", sovrelapp.DefaultConfigPath(), "agent", "run"}, os.Stdout, os.Stderr)
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	background := len(os.Args) == 2 && os.Args[1] == "--background"
	var afterUpdate string
	if len(os.Args) >= 3 && (os.Args[1] == "--after-update" || (runtime.GOOS == "darwin" && os.Args[1] == "--mac-update-result")) {
		afterUpdate = os.Args[2]
		background = len(os.Args) == 4 && os.Args[3] == "--background"
	}
	smoke := len(os.Args) == 2 && os.Args[1] == "--smoke-test"
	noTray := len(os.Args) == 2 && os.Args[1] == "--no-tray"
	if !smoke {
		relaunched, err := ensureDesktopElevation(os.Args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return
		}
		if relaunched {
			return
		}
	}
	appID := "fr.crdf.sovrel"
	if smoke {
		// Hosted Windows runners do not provide a normal desktop profile for
		// Fyne preferences. Keep the smoke window free of persistent settings.
		if runtime.GOOS == "windows" {
			appID = ""
		} else {
			appID = "fr.crdf.sovrel.smoke"
		}
	}
	if runtime.GOOS == "linux" {
		if err := prepareDesktopCache(); err != nil {
			fyne.LogError("Could not prepare the desktop cache", err)
		}
	}
	a := fyneapp.NewWithID(appID)
	var languageErr error
	desktopMessages, languageErr = loadDesktopMessages(selectedDesktopLanguage(a.Preferences()).code)
	if languageErr != nil {
		fyne.LogError("Could not load the desktop language", languageErr)
	}
	a.Settings().SetTheme(sovrelTheme{})
	icon := fyne.NewStaticResource("sovrel.png", appIcon())
	a.SetIcon(icon)
	window := a.NewWindow(productName)
	ui := newDesktopUI(a, window)
	ui.windowHidden = background
	ui.fx.systemReduced = reduceMotion()
	ui.syncMotion()
	desk, hasTray := a.(desktop.App)
	hasTray = hasTray && !noTray
	if runtime.GOOS == "darwin" && hasTray && !smoke {
		ui.setDockIcon = setDockIconVisible
	}
	ui.service.onNotify = func(title, body string) error {
		return sendDesktopNotification(a, title, body)
	}
	ui.service.onLine = ui.onOperationLine
	ui.service.onProgress = ui.onOperationProgress
	ui.service.onAgentStatus = ui.onAgentStatus
	ui.service.onAgentActivity = func(active bool) {
		ui.dispatch(func() {
			ui.agentStateKnown = true
			ui.agentTaskActive = active
			ui.maybeInstallUpdate()
		})
	}
	window.SetContent(ui.content())
	if !smoke {
		ui.lockDesktop()
	}
	a.Lifecycle().SetOnEnteredForeground(func() {
		go func() {
			reduced := reduceMotion()
			ui.dispatch(func() {
				ui.fx.systemReduced = reduced
				ui.syncMotion()
			})
		}()
	})
	window.Resize(fyne.NewSize(1100, 760))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	window.SetCloseIntercept(func() {
		ui.windowHidden = true
		ui.syncMotion()
		ui.fx.notice.hide()
		window.Hide()
		ui.lockDesktop()
		ui.guardHiddenWindow(ctx, true)
	})
	if hasTray {
		ui.configureTray(desk, icon)
	} else {
		window.SetCloseIntercept(nil)
	}
	// GLFW sets the activation policy when it creates the tray window.
	if runtime.GOOS == "darwin" && !smoke {
		showDock := !hasTray || a.Preferences().Bool(prefShowDockIcon)
		if err := setDockIconVisible(showDock); err != nil {
			fyne.LogError("Could not apply the Dock icon setting", err)
		}
	}
	defer ui.service.shutdown()
	if !smoke {
		installFileService(ui)
		if len(os.Args) == 3 && os.Args[1] == "--restore-file" {
			path := os.Args[2]
			fyne.Do(func() { ui.fileRequest(path) })
		}
		go ui.service.monitorAgent(ctx)
		go ui.watchDisplay(ctx)
		if afterUpdate != "" {
			a.Preferences().SetString(prefLastUpdateCheck, time.Now().UTC().Format(time.RFC3339))
			ui.showUpdateOutcome(afterUpdate)
		}
		go ui.monitorUpdates(ctx, afterUpdate == "")
		ui.refresh()
		if runtime.GOOS == "windows" && len(os.Args) == 2 && os.Args[1] == "--new-plan" {
			fyne.Do(func() {
				if ui.privacy.locked {
					ui.pendingNewPlan = true
					return
				}
				ui.startNewPlan()
			})
		}
	} else {
		// Keep the smoke test independent of network and user preferences.
		time.AfterFunc(250*time.Millisecond, func() {
			fyne.Do(func() {
				ui.setManualTrayBackup(true)
				ui.operationTitle.SetText(tr("Backup"))
				ui.operationPanel.Show()
				ui.presentProgress(sovrelapp.OperationProgress{Phase: sovrelapp.PhasePrepare}, time.Now())
			})
		})
		time.AfterFunc(500*time.Millisecond, func() {
			fyne.Do(func() {
				ui.presentProgress(sovrelapp.OperationProgress{Phase: sovrelapp.PhaseBackup, Total: 1024}, time.Now())
			})
		})
		time.AfterFunc(700*time.Millisecond, func() {
			fyne.Do(func() {
				ui.presentProgress(sovrelapp.OperationProgress{Phase: sovrelapp.PhaseBackup, Total: 1024, Done: 720, Stats: model.Stats{Files: 2, ProcessedBytes: 720}}, time.Now())
			})
		})
		time.AfterFunc(800*time.Millisecond, func() { fyne.Do(func() { ui.setManualAttention(true) }) })
		time.AfterFunc(1500*time.Millisecond, func() {
			fyne.Do(func() {
				ui.setManualTrayBackup(false)
				ui.progress.Hide()
				ui.operationPanel.Hide()
				ui.updateTaskbar(0, false, false)
			})
		})
		time.AfterFunc(1800*time.Millisecond, func() { fyne.Do(func() { ui.setManualAttention(false) }) })
		time.AfterFunc(2*time.Second, func() { fyne.Do(a.Quit) })
	}
	if background {
		window.Hide()
		ui.guardHiddenWindow(ctx, false)
	} else {
		window.Show()
	}
	a.Run()
}
