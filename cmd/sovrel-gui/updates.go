//go:build darwin || windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/update"
)

type UpdateInfo struct {
	Current   string `json:"current"`
	Available bool   `json:"available"`
	Tag       string `json:"tag,omitempty"`
	Archive   string `json:"archive,omitempty"`
}

func (s *Service) CheckUpdate() (UpdateInfo, error) {
	result := UpdateInfo{Current: app.Version}
	candidate, err := update.NewClient().CheckForPlatform(context.Background(), app.Version, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return result, err
	}
	if candidate != nil {
		result.Available, result.Tag, result.Archive = true, candidate.Tag, candidate.Archive
	}
	return result, nil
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
