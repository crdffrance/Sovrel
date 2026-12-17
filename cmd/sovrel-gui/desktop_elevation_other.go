//go:build !windows

package main

// Unix desktop profiles use their own user identity. System profiles are
// configured separately by the privileged CLI.
func ensureDesktopElevation([]string) (bool, error) { return false, nil }

func (u *desktopUI) canCreatePlan() bool { return true }
