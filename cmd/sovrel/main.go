package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"sovrel.local/sovrel/internal/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "sovrel:", err)
		os.Exit(1)
	}
}
