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
	Current   string                     `json:"current"`
	Available bool                       `json:"available"`
	Tag       string                     `json:"tag,omitempty"`
	Archive   string                     `json:"archive,omitempty"`
	Previous  bool                       `json:"previous"`
	Status    update.DesktopUpdateStatus `json:"status"`
	Error     string                     `json:"error,omitempty"`
}

func (s *Service) CheckUpdate(channel string) (UpdateInfo, error) {
	result := UpdateInfo{Current: app.Version}
	if targets, err := update.InstalledDesktopTargets(); err == nil {
		result.Status, _ = update.ReadDesktopUpdateStatus(targets.CLI)
		_, cliErr := os.Stat(targets.CLI + ".previous")
		_, guiErr := os.Stat(targets.GUI + ".previous")
		result.Previous = cliErr == nil && guiErr == nil
	}
	if result.Status.Request == "" && result.Status.State == "complete" && update.NewerVersion(result.Status.Version, result.Current) {
		// The system updater already installed the newer version. A
		// running window keeps its version until the next launch.
		return result, nil
	}
	candidate, err := update.NewClient().CheckForPlatformChannel(context.Background(), app.Version, runtime.GOOS, runtime.GOARCH, channel)
	if err != nil {
		result.Error = err.Error()
		return result, nil
	}
	if candidate != nil {
		result.Available, result.Tag, result.Archive = true, candidate.Tag, candidate.Archive
	}
	return result, nil
}

func changeAutomaticUpdatePolicy(policy string) error {
	if installerMigrationNeeded() {
		return errors.New("install the current macOS package once to enable automatic updates")
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return err
	}
	return runElevatedCLI(targets.CLI, []string{"update", "--automatic-policy=" + policy})
}

func (s *Service) InstallUpdate(rollback bool, channel string, background bool) (string, error) {
	if channel != "stable" && channel != "preview" {
		return "", errors.New(tr("update channel must be stable or preview"))
	}
	if installerMigrationNeeded() {
		if rollback {
			return "", errors.New("a previous version is unavailable until the macOS installation is migrated")
		}
		return prepareInstallerMigration(channel)
	}
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(targets.CLI); err != nil {
		return "", err
	}
	if err := launchElevatedDesktopUpdate(targets.CLI, rollback, os.Getpid(), channel, background); err != nil {
		return "", err
	}
	return productName + " is restarting to finish installation.", nil
}

func (u *desktopUI) showUpdateOutcome(request string) {
	targets, err := update.InstalledDesktopTargets()
	if err != nil {
		return
	}
	_, cliErr := os.Stat(targets.CLI + ".previous")
	_, guiErr := os.Stat(targets.GUI + ".previous")
	if cliErr == nil && guiErr == nil {
		u.updateRollback.Enable()
	}
	status, err := update.ReadDesktopUpdateStatus(targets.CLI)
	if err != nil || status.Request != request || (status.State != "complete" && status.State != "failed") {
		u.status.SetText(tr("%s reopened. The update result could not be read.", productName))
		return
	}
	outcome := "Completed"
	message := status.Message
	if status.State == "failed" {
		outcome = needsAttentionOutcome
		message = tr("The desktop update failed. Open Activity for details.")
		_ = u.service.notifyFor("update", "Update failed", "Open "+productName+" to see the result.")
	} else {
		_ = u.service.notifyFor("update", productName+" updated", status.Message)
	}
	u.recordActivity(activityResult{When: status.Time, Plan: productName, Operation: "Desktop update", Outcome: outcome, Detail: status.Message})
	u.status.setOutcome(message, outcome)
	u.setManualAttention(outcome == needsAttentionOutcome)
	u.updateText.SetText(message)
}

func (s *Service) DownloadUpdate() (string, error) {
	client := update.NewClient()
	candidate, err := client.CheckForPlatform(context.Background(), app.Version, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	if candidate == nil {
		return "", errors.New(productName + " is already up to date")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	path, err := client.DownloadVerified(context.Background(), candidate, filepath.Join(home, "Downloads"))
	if err != nil {
		return "", err
	}
	return "Verified " + productName + " " + candidate.Tag + " archive saved to " + path + ". Close " + productName + ", extract the archive, and run its installer to keep your current repository.", nil
}
