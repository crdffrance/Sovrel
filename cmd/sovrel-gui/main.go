//go:build darwin || windows

package main

import (
	"embed"
	"fmt"
	"log"
	"os"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

//go:embed all:frontend
var assets embed.FS

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(sovrelapp.Version)
		return
	}
	background := len(os.Args) == 2 && os.Args[1] == "--background"
	notifier := notifications.New()
	service := &Service{notifications: notifier}
	var window *application.WebviewWindow
	app := application.New(application.Options{
		Name:        "Sovrel",
		Description: "Secure backups",
		Services:    []application.Service{application.NewService(notifier), application.NewService(service)},
		Assets:      application.AssetOptions{Handler: application.BundledAssetFileServer(assets)},
		Mac:         application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: false},
		Windows:     application.WindowsOptions{DisableQuitOnLastWindowClosed: true},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "fr.crdf.sovrel.gui",
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				if len(data.Args) == 2 && data.Args[1] == "--background" {
					return
				}
				if window != nil {
					window.Show().Focus()
				}
			},
		},
	})
	service.events = app.Event
	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Sovrel", Width: 1120, Height: 760, MinWidth: 850, MinHeight: 580,
		URL: "/", Hidden: background, BackgroundColour: application.NewRGB(16, 25, 38),
	})
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		event.Cancel()
		window.Hide()
	})
	icon := appIcon()
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) { app.SetIcon(icon) })
	tray := app.SystemTray.New()
	tray.SetIcon(icon).OnClick(func() { window.Show().Focus() }).OnDoubleClick(func() { window.Show().Focus() })
	tray.SetTooltip("Sovrel backups")
	menu := application.NewMenu()
	menu.Add("Open Sovrel").OnClick(func(*application.Context) { window.Show().Focus() })
	menu.Add("Back up now").OnClick(func(*application.Context) { go service.BackupNow() })
	menu.AddSeparator()
	menu.Add("Quit Sovrel").OnClick(func(*application.Context) { app.Quit() })
	tray.SetMenu(menu)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
