//go:build darwin || windows

package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend
var assets embed.FS

func main() {
	app := application.New(application.Options{
		Name:        "Sovrel",
		Description: "Secure backups",
		Services:    []application.Service{application.NewService(&Service{})},
		Assets:      application.AssetOptions{Handler: application.BundledAssetFileServer(assets)},
		Mac:         application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Sovrel", Width: 1120, Height: 760, MinWidth: 850, MinHeight: 580,
		URL: "/", BackgroundColour: application.NewRGB(16, 25, 38),
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
