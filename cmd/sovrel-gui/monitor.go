//go:build darwin || windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	"sovrel.local/sovrel/internal/app"
)

func (s *Service) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	go s.monitorAgent(ctx)
	return nil
}

func (s *Service) monitorAgent(ctx context.Context) {
	timer := time.NewTicker(45 * time.Second)
	defer timer.Stop()
	last := ""
	for {
		if setup, _ := setupState(app.DefaultConfigPath()); !setup {
			var output, logs bytes.Buffer
			s.mu.Lock()
			err := app.Run(ctx, []string{"--config", app.DefaultConfigPath(), "agent", "status"}, &output, &logs)
			s.mu.Unlock()
			if err == nil {
				problems := agentErrors(output.String())
				if problems != "" && problems != last {
					_ = s.notify("Scheduled backup needs attention", "Open Sovrel to review the agent error.")
					if s.events != nil {
						s.events.Emit("agent:error", problems)
					}
				}
				last = problems
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func agentErrors(status string) string {
	var found []string
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "last_error=") || strings.HasPrefix(line, "last_verify_error=") || strings.HasPrefix(line, "last_prune_error=") {
			found = append(found, line)
		}
	}
	return strings.Join(found, "\n")
}

func (s *Service) notify(title, body string) error {
	if s.notifications == nil {
		return fmt.Errorf("system notifications are unavailable")
	}
	return s.notifications.SendNotification(notifications.NotificationOptions{
		ID: fmt.Sprintf("sovrel-%d", time.Now().UnixNano()), Title: title, Body: body, ThreadID: "sovrel-alerts",
	})
}

func (s *Service) EnableNotifications() (string, error) {
	if s.notifications == nil {
		return "", fmt.Errorf("system notifications are unavailable")
	}
	approved, err := s.notifications.RequestNotificationAuthorization()
	if err != nil {
		return "", err
	}
	if !approved {
		return "", fmt.Errorf("allow Sovrel notifications in the operating system settings")
	}
	if err := s.notify("Sovrel alerts enabled", "Backup failures will appear here while Sovrel is running in the tray."); err != nil {
		return "", fmt.Errorf("could not deliver a test notification: %w", err)
	}
	return "System notifications enabled.", nil
}

func (s *Service) StartupStatus() (bool, error) { return desktopStartupStatus() }

func (s *Service) SetStartup(enabled bool) (string, error) {
	if err := setDesktopStartup(enabled); err != nil {
		return "", err
	}
	if enabled {
		return "Sovrel will open in the system tray when you sign in.", nil
	}
	return "Sovrel will no longer open when you sign in. The scheduled backup agent is unchanged.", nil
}
