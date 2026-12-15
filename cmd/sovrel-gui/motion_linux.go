package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

func reduceMotion() bool {
	if os.Getenv("GTK_ANIMATIONS") == "0" {
		return true
	}
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" || os.Geteuid() == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/bin/gsettings", "get", "org.gnome.desktop.interface", "enable-animations").Output()
	return err == nil && strings.TrimSpace(string(output)) == "false"
}
