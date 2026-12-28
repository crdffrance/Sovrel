package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/update"
)

func runUpdate(ctx context.Context, args []string, input io.Reader, out io.Writer) error {
	if len(args) == 1 {
		if args[0] == "--scheduled" || args[0] == "--requested" {
			ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()
			return runScheduledWorker(ctx, out, args[0] == "--requested")
		}
		if policy, ok := strings.CutPrefix(args[0], "--automatic-policy="); ok {
			return update.SetAutomaticPolicy(policy)
		}
	}
	colors := modeFor(out).colors
	flags := flag.NewFlagSet("update", flag.ContinueOnError)
	flags.SetOutput(out)
	check := flags.Bool("check", false, "check for a newer signed release")
	yes := flags.Bool("yes", false, "install without a confirmation prompt")
	rollback := flags.Bool("rollback", false, "restore the previous executable")
	desktop := flags.Bool("desktop", false, "update the desktop CLI and GUI together")
	worker := flags.Bool("desktop-worker", false, "internal desktop update worker")
	waitPID := flags.Int("wait-pid", 0, "wait for the desktop process to exit")
	request := flags.String("desktop-request", "", "internal desktop update request ID")
	channel := flags.String("channel", "stable", "update channel: stable or preview")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || (*rollback && (*check || *yes)) || (*check && *yes) || *waitPID < 0 || (*waitPID > 0 && !*desktop && !*worker) || (*request != "" && (*waitPID == 0 || (!*desktop && !*worker))) {
		return errors.New("use update, update --check, update --yes, or update --rollback")
	}
	if *request != "" && (len(*request) < 26 || len(*request) > 64) {
		return errors.New("invalid desktop update request ID")
	}
	if *channel != "stable" && *channel != "preview" {
		return errors.New("update channel must be stable or preview")
	}
	// Debian ships sovrel-gui even on headless servers. Only an explicit
	// desktop request needs the asynchronous handoff on Linux.
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" || *desktop || *worker {
		if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			return errors.New("desktop updates require Linux, Windows or macOS")
		}
		if *worker {
			if !*desktop && !*check && !*yes {
				return update.RunDesktopWorker(ctx, *rollback, *waitPID, Version, *channel, *request, out)
			}
			return errors.New("invalid desktop worker options")
		}
		if *request != "" {
			if !*yes && !*rollback || *check {
				return errors.New("invalid desktop update request options")
			}
			return update.StartDesktopWorker(ctx, *rollback, *waitPID, *channel, *request)
		}
		targets, err := update.InstalledDesktopTargets()
		if err != nil {
			return err
		}
		if *rollback {
			if err := update.StartDesktopWorker(ctx, true, *waitPID, *channel, ""); err != nil {
				return err
			}
			fmt.Fprintln(out, "Sovrel rollback started. Close the desktop app; reopen it after completion.")
			return nil
		}
		client := update.NewClient()
		candidate, err := client.CheckForPlatformChannel(ctx, Version, runtime.GOOS, runtime.GOARCH, *channel)
		if err != nil {
			return err
		}
		if candidate == nil {
			if err := update.CheckInstalledPair(ctx, Version); err != nil {
				return err
			}
			fmt.Fprintf(out, "Sovrel %s is up to date.\n", colors.paint(green, Version))
			return nil
		}
		fmt.Fprintf(out, "Sovrel %s is available (installed: %s).\n", colors.paint(cyan, candidate.Tag), Version)
		if *check {
			return nil
		}
		if !*yes {
			fmt.Fprint(out, "Install this verified desktop update? ", colors.paint(yellow, "[y/N]"), ": ")
			answer, readErr := bufio.NewReader(input).ReadString('\n')
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return readErr
			}
			if strings.ToLower(strings.TrimSpace(answer)) != "y" && strings.ToLower(strings.TrimSpace(answer)) != "yes" {
				fmt.Fprintln(out, "Update cancelled.")
				return nil
			}
		}
		if err := update.StartDesktopWorker(ctx, false, *waitPID, *channel, ""); err != nil {
			return err
		}
		fmt.Fprintf(out, "Installing verified Sovrel %s in the background. Close the desktop app; reopen it after completion. Status: %s\n", candidate.Tag, targets.CLI+".update-status.json")
		return nil
	}
	target, err := update.InstalledTarget()
	if err != nil {
		return err
	}
	client := update.NewClient()
	if *rollback {
		version, err := client.RunLinuxTerminal(ctx, target, nil, true, out)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Restored Sovrel %s.\n", colors.paint(green, version))
		return nil
	}
	candidate, err := client.CheckForPlatformChannel(ctx, Version, "linux", runtime.GOARCH, *channel)
	if err != nil {
		return err
	}
	if candidate == nil {
		if err := update.CheckInstalledPair(ctx, Version); err != nil {
			return err
		}
		fmt.Fprintf(out, "Sovrel %s is up to date.\n", colors.paint(green, Version))
		return nil
	}
	fmt.Fprintf(out, "Sovrel %s is available (installed: %s).\n", colors.paint(cyan, candidate.Tag), Version)
	if *check {
		return nil
	}
	if !*yes {
		fmt.Fprint(out, "Install this verified update? ", colors.paint(yellow, "[y/N]"), ": ")
		answer, err := bufio.NewReader(input).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if strings.ToLower(strings.TrimSpace(answer)) != "y" && strings.ToLower(strings.TrimSpace(answer)) != "yes" {
			fmt.Fprintln(out, "Update cancelled.")
			return nil
		}
	}
	fmt.Fprintf(out, "Downloading and verifying Sovrel %s...\n", colors.paint(cyan, candidate.Tag))
	if _, err := client.RunLinuxTerminal(ctx, target, candidate, false, out); err != nil {
		return err
	}
	fmt.Fprintf(out, "Installed Sovrel %s. To restore the previous version, run sovrel update --rollback.\n", colors.paint(green, candidate.Tag))
	return nil
}

func runUninstall(ctx context.Context, args []string, out, log io.Writer) error {
	keepData := false
	for _, arg := range args {
		switch arg {
		case "--keep-data":
			keepData = true
		case "--purge-local", "--yes", "--help", "-h": // older installer options
		default:
			return fmt.Errorf("unknown uninstall option %q", arg)
		}
	}
	if keepData {
		for _, arg := range args {
			if arg == "--purge-local" {
				return errors.New("--keep-data and --purge-local cannot be combined")
			}
		}
	}
	if runtime.GOOS == "windows" {
		return uninstallWindows(args, keepData, out)
	}
	help := false
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			help = true
		}
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	helper := ""
	switch path {
	case macProtectedCLI:
		if runtime.GOOS != "darwin" {
			return errors.New("uninstall requires an installed Sovrel executable")
		}
		helper = macProtectedRoot + "/bin/sovrel-uninstall"
	case "/usr/local/bin/sovrel":
		if runtime.GOOS == "darwin" {
			helper = macProtectedRoot + "/bin/sovrel-uninstall"
		} else {
			helper = "/usr/local/sbin/sovrel-uninstall"
		}
	case "/volume1/sovrel-admin/bin/sovrel":
		helper = "/volume1/sovrel-admin/uninstall.sh"
	default:
		return errors.New("uninstall requires an installed Sovrel executable")
	}
	if info, err := os.Lstat(helper); err != nil {
		return fmt.Errorf("uninstall helper is unavailable: %w", err)
	} else if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("uninstall helper must be an executable regular file: %s", helper)
	}
	if err := validateInstalledUninstallHelper(helper); err != nil {
		return err
	}
	helperArgs, err := uninstallHelperArgs(ctx, helper, keepData, help)
	if err != nil {
		return err
	}
	if !keepData && !help {
		for _, dir := range uninstallLocalDirs(path) {
			if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing to remove symbolic link at %s", dir)
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if !help && runtime.GOOS == "linux" && path == "/usr/local/bin/sovrel" {
		if _, err := os.Stat("/run/systemd/system"); err == nil {
			// The installed helper may predate the current binary after an update.
			// Stop and check services here before any helper can remove local state.
			for _, args := range [][]string{
				{"disable", "--now", "sovrel-daemon.service"},
				{"disable", "--now", "sovrel-backup.timer"},
				{"stop", "sovrel-backup.service"},
			} {
				_ = exec.CommandContext(ctx, "/usr/bin/systemctl", args...).Run()
			}
			for _, unit := range []string{"sovrel-daemon.service", "sovrel-backup.service"} {
				if exec.CommandContext(ctx, "/usr/bin/systemctl", "is-active", "--quiet", unit).Run() == nil {
					return fmt.Errorf("%s is still running; stop it before uninstalling", unit)
				}
			}
		}
	}
	command := exec.CommandContext(ctx, helper, helperArgs...)
	command.Stdin = os.Stdin
	command.Stdout = out
	command.Stderr = log
	if err := command.Run(); err != nil {
		return fmt.Errorf("uninstall: %w", err)
	}
	if help {
		return nil
	}
	if !keepData {
		// Upgraded binaries may still have the older uninstall helper installed.
		// Finish removal of directories that helper versions used to retain.
		for _, dir := range uninstallLocalDirs(path) {
			if err := os.RemoveAll(dir); err != nil {
				return fmt.Errorf("remove %s: %w", dir, err)
			}
		}
	}
	for _, suffix := range []string{".previous", ".update.lock"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove updater file %s: %w", suffix, err)
		}
	}
	return nil
}

func uninstallHelperArgs(ctx context.Context, helper string, keepData, help bool) ([]string, error) {
	if help {
		return []string{"--help"}, nil
	}
	if !keepData {
		// Old installed helpers require these options. New helpers accept them too.
		return []string{"--purge-local", "--yes"}, nil
	}
	// Updated helpers purge by default; older ones retain data by default.
	usage, err := exec.CommandContext(ctx, helper, "--help").Output()
	if err != nil {
		return nil, fmt.Errorf("check uninstall helper: %w", err)
	}
	if bytes.Contains(usage, []byte("--keep-data")) {
		return []string{"--keep-data"}, nil
	}
	return nil, nil
}

func uninstallLocalDirs(binary string) []string {
	if runtime.GOOS == "darwin" {
		return nil
	}
	switch binary {
	case "/usr/local/bin/sovrel":
		return []string{"/etc/sovrel", "/var/lib/sovrel", "/root/sovrel-recovery-kit"}
	case "/volume1/sovrel-admin/bin/sovrel":
		return []string{"/volume1/sovrel-admin", "/volume1/sovrel-repository"}
	default:
		return nil
	}
}
