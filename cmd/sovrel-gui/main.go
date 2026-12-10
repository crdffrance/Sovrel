package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"fyne.io/fyne/v2"
	fyneapp "fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/driver/desktop"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

func main() {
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
		if err := sovrelapp.Run(context.Background(), []string{"--config", sovrelapp.DefaultConfigPath(), "agent", "run"}, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	background := len(os.Args) == 2 && os.Args[1] == "--background"
	smoke := len(os.Args) == 2 && os.Args[1] == "--smoke-test"
	noTray := len(os.Args) == 2 && os.Args[1] == "--no-tray"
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
	a := fyneapp.NewWithID(appID)
	a.Settings().SetTheme(sovrelTheme{})
	icon := fyne.NewStaticResource("sovrel.png", appIcon())
	a.SetIcon(icon)
	window := a.NewWindow("Sovrel")
	ui := newDesktopUI(a, window)
	ui.service.onNotify = func(title, body string) error {
		a.SendNotification(fyne.NewNotification(title, body))
		return nil
	}
	ui.service.onQuit = func() { fyne.Do(a.Quit) }
	ui.service.onLine = ui.onOperationLine
	ui.service.onProgress = ui.onOperationProgress
	ui.service.onAgentStatus = ui.onAgentStatus
	window.SetContent(ui.content())
	window.Resize(fyne.NewSize(1100, 760))
	window.SetCloseIntercept(window.Hide)
	if desk, ok := a.(desktop.App); ok && !noTray {
		menu := fyne.NewMenu("Sovrel",
			fyne.NewMenuItem("Open Sovrel", func() { window.Show(); window.RequestFocus() }),
			fyne.NewMenuItem("Back up now", func() { ui.backupNow() }),
			fyne.NewMenuItemSeparator(),
			fyne.NewMenuItem("Quit Sovrel", a.Quit),
		)
		desk.SetSystemTrayMenu(menu)
	} else {
		window.SetCloseIntercept(nil)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !smoke {
		go ui.service.monitorAgent(ctx)
		go ui.monitorUpdates(ctx)
		ui.refresh()
	} else {
		// Keep the smoke test independent of network and user preferences.
		time.AfterFunc(time.Second, func() { fyne.Do(a.Quit) })
	}
	if background {
		window.Hide()
	} else {
		window.Show()
	}
	a.Run()
}
