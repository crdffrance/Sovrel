//go:build !linux

package main

import "context"

func (u *desktopUI) guardHiddenWindow(context.Context, bool) {}
