//go:build !darwin && !linux && !windows

package update

import "os"

func requireTrustedDesktopTargets(DesktopTargets) error { return nil }
func requireTrustedAutomaticCLI(string) error           { return nil }
func requireTrustedRollbackSeal(string) error           { return nil }
func protectRollbackSeal(file *os.File) error           { return file.Chmod(0600) }
