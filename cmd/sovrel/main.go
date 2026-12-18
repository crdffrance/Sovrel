package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/maint"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.RunCLI(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		switch err.(type) {
		case app.PartialBackupError, maint.PartialRestoreError:
			os.Exit(3)
		}
		os.Exit(1)
	}
}
