package app

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"sovrel.local/sovrel/internal/update"
)

func runUpdate(ctx context.Context, args []string, input io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	flags.SetOutput(out)
	check := flags.Bool("check", false, "check for a newer signed release")
	yes := flags.Bool("yes", false, "install without a confirmation prompt")
	rollback := flags.Bool("rollback", false, "restore the previous executable")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || (*rollback && (*check || *yes)) || (*check && *yes) {
		return errors.New("use update, update --check, update --yes, or update --rollback")
	}
	target, err := update.InstalledTarget()
	if err != nil {
		return err
	}
	if *rollback {
		version, err := update.Rollback(ctx, target)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Restored Sovrel %s.\n", version)
		return nil
	}
	client := update.NewClient()
	candidate, err := client.Check(ctx, Version, runtime.GOARCH)
	if err != nil {
		return err
	}
	if candidate == nil {
		fmt.Fprintf(out, "Sovrel %s is up to date.\n", Version)
		return nil
	}
	fmt.Fprintf(out, "Sovrel %s is available (installed: %s).\n", candidate.Tag, Version)
	if *check {
		return nil
	}
	if !*yes {
		fmt.Fprint(out, "Install this verified update? [y/N]: ")
		answer, err := bufio.NewReader(input).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if strings.ToLower(strings.TrimSpace(answer)) != "y" && strings.ToLower(strings.TrimSpace(answer)) != "yes" {
			fmt.Fprintln(out, "Update cancelled.")
			return nil
		}
	}
	if err := client.Apply(ctx, candidate, target); err != nil {
		return err
	}
	fmt.Fprintf(out, "Installed Sovrel %s. The previous executable is available with sovrel update --rollback.\n", candidate.Tag)
	return nil
}

func runUninstall(ctx context.Context, args []string, out, log io.Writer) error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	helper := ""
	switch path {
	case "/usr/local/bin/sovrel":
		helper = "/usr/local/sbin/sovrel-uninstall"
	case "/volume1/sovrel-admin/bin/sovrel":
		helper = "/volume1/sovrel-admin/uninstall.sh"
	default:
		return errors.New("uninstall requires an installed Sovrel executable")
	}
	command := exec.CommandContext(ctx, helper, args...)
	command.Stdin = os.Stdin
	command.Stdout = out
	command.Stderr = log
	if err := command.Run(); err != nil {
		return fmt.Errorf("uninstall: %w", err)
	}
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return nil
		}
	}
	for _, suffix := range []string{".previous", ".update.lock"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove updater file %s: %w", suffix, err)
		}
	}
	return nil
}
