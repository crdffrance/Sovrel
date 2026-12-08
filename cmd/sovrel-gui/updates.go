//go:build darwin || windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/update"
)

type UpdateInfo struct {
	Current   string                     `json:"current"`
	Available bool                       `json:"available"`
	Tag       string                     `json:"tag,omitempty"`
	Archive   string                     `json:"archive,omitempty"`
	Previous  bool                       `json:"previous"`
	Status    update.DesktopUpdateStatus `json:"status"`
	Error     string                     `json:"error,omitempty"`
}

func (s *Service) CheckUpdate() (UpdateInfo, error) {
	result := UpdateInfo{Current: app.Version}
	if targets, err := update.InstalledDesktopTargets(); err == nil {
		result.Status, _ = update.ReadDesktopUpdateStatus(targets.CLI)
		_, cliErr := os.Stat(targets.CLI + ".previous")
		_, guiErr := os.Stat(targets.GUI + ".previous")
		result.Previous = cliErr == nil && guiErr == nil
	}
	candidate, err := update.NewClient().CheckForPlatform(context.Background(), app.Version, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		result.Error = err.Error()
		return result, nil
	}
	if candidate != nil {
		result.Available, result.Tag, result.Archive = true, candidate.Tag, candidate.Archive
	}
	return result, nil
}

func (s *Service) InstallUpdate(rollback bool) (string, error) {
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(targets.CLI); err != nil {
		return "", err
	}
	if err := launchElevatedDesktopUpdate(targets.CLI, rollback, os.Getpid()); err != nil {
		return "", err
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		application.Get().Quit()
	}()
	return "Sovrel is closing so both desktop executables can be updated. Reopen Sovrel shortly to see the result.", nil
}

func (s *Service) DownloadUpdate() (string, error) {
	client := update.NewClient()
	candidate, err := client.CheckForPlatform(context.Background(), app.Version, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	if candidate == nil {
		return "", errors.New("Sovrel is already up to date")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path, err := client.DownloadVerified(context.Background(), candidate, filepath.Join(home, "Downloads"))
	if err != nil {
		return "", err
	}
	return "Verified Sovrel " + candidate.Tag + " archive saved to " + path + ". Close Sovrel, extract the archive, and run its installer to keep your current repository.", nil
}
