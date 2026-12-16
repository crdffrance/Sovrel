package app

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
)

// Rescue opens the disconnected repository with the same read-only session as
// the desktop wizard. No profile, local vault or temporary secret is needed.
func runRescue(ctx context.Context, args []string, input io.Reader, out io.Writer, journal *runLog) error {
	flags := flag.NewFlagSet("rescue", flag.ContinueOnError)
	flags.SetOutput(out)
	source := flags.String("from", "", "absolute path of the disconnected local repository")
	target := flags.String("to", "", "absolute path of a new output directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("use rescue [--from DIR] [--to NEW_DIR]")
	}
	p := setupPrompt{in: bufio.NewReader(input), out: out}
	if file, ok := input.(*os.File); ok {
		info, err := file.Stat()
		if err != nil || file != os.Stdin || info.Mode()&os.ModeCharDevice == 0 {
			return errors.New("rescue needs an interactive terminal. For scripted recovery use --read-only with snapshots or restore")
		}
		p.hideSecrets = true
	}
	fmt.Fprintln(out, "Offline recovery. Disconnect this copy from all writers. Sovrel reads it without a lock.")
	var err error
	if *source == "" {
		*source, err = p.ask("Repository folder (absolute path, including any prefix)", "")
		if err != nil {
			return err
		}
	}
	req := DesktopSetup{RepositoryType: "local", LocalPath: *source}
	prefixes, err := RecoveryPrefixes(ctx, req)
	if err != nil {
		return err
	}
	if len(prefixes) > 1 {
		for i, name := range prefixes {
			fmt.Fprintf(out, "%d  %q\n", i+1, name)
		}
		answer, err := p.ask("Backup folder number", "")
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(answer)
		if err != nil || n < 1 || n > len(prefixes) {
			return errors.New("choose a listed backup folder number")
		}
		req.Prefix = prefixes[n-1]
		if err := TestDesktopRecoverySource(ctx, req); err != nil {
			return err
		}
	} else {
		req.Prefix = prefixes[0]
	}
	if req.Prefix != "" {
		fmt.Fprintf(out, "Backup folder %q\n", req.Prefix)
	}
	available, probeErr := DesktopPhraseRecoveryAvailable(ctx, req)
	method := "kit"
	if probeErr != nil {
		journal.warn("Cannot check phrase recovery. Try the original recovery kit. %v", probeErr)
	} else if available {
		method, err = p.ask("Unlock with phrase or kit", "phrase")
		if err != nil {
			return err
		}
	} else {
		fmt.Fprintln(out, "This repository needs its original recovery kit.")
	}
	switch strings.ToLower(method) {
	case "phrase":
		req.Phrase, err = p.secret("Recovery phrase (hidden)")
		if err == nil && req.Phrase == "" {
			return errors.New("enter the original recovery phrase")
		}
	case "kit":
		req.RecoveryKit, err = p.ask("Trusted kit folder with private.json and fingerprint.txt", "")
	default:
		return errors.New("choose phrase or kit")
	}
	if err != nil {
		return err
	}
	history, points, err := OpenDesktopRecoverySession(ctx, req)
	req.Phrase = ""
	if err != nil {
		return err
	}
	point, err := chooseRescuePoint(p, points)
	if err != nil {
		return err
	}
	if point == nil {
		fmt.Fprintln(out, "Recovery cancelled.")
		return nil
	}
	if *target == "" {
		*target, err = p.ask("New folder on the restore disk (absolute path)", "")
		if err != nil {
			return err
		}
	}
	if !filepath.IsAbs(*target) || desktopPathInside(*target, *source) {
		return errors.New("choose a new absolute destination outside the repository")
	}
	dest := filepath.Clean(*target)
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return errors.New("destination already exists. Choose a new folder to keep existing files safe")
	}
	if info, err := os.Stat(filepath.Dir(dest)); err != nil || !info.IsDir() {
		return errors.New("the parent folder must exist. Check the restore disk is mounted")
	}
	fmt.Fprintf(out, "Selected %q on %q, %s\nSnapshot %s\nRestore to %q\n", point.Job, point.Host, point.Created.UTC().Format(time.RFC3339), point.ID, dest)
	if n := point.OmittedEntries(); n > 0 {
		journal.warn("Partial backup. %d omitted entries cannot be recovered from this point.", n)
	}
	if point.ChangeAlert != "" {
		journal.warn("Change alert for this point: %q. Check the date before restoring.", point.ChangeAlert)
	}
	ok, err := p.yes("Restore this point")
	if err != nil {
		return err
	}
	if !ok {
		fmt.Fprintln(out, "Recovery cancelled.")
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := history.restoreOfflineWithLog(ctx, point.ID, nil, dest, journal); err != nil {
		return err
	}
	if n := point.OmittedEntries(); n > 0 {
		journal.warn("Restored available files to %q. The original backup omitted %d entries.", dest, n)
	} else {
		journal.success("Restored files to %q. Check them before disconnecting the disk.", dest)
	}
	return nil
}

// Numbers stay tied to the authenticated IDs, even if a different snapshot
// appears on disk before confirmation.
func chooseRescuePoint(p setupPrompt, points []model.Snapshot) (*model.Snapshot, error) {
	if len(points) == 0 {
		return nil, errors.New("no committed restore points in this repository")
	}
	const page = 10
	for start := 0; ; {
		end := min(start+page, len(points))
		fmt.Fprintf(p.out, "Restore points %d–%d of %d (UTC)\n", start+1, end, len(points))
		for i := start; i < end; i++ {
			s := points[i]
			fmt.Fprintf(p.out, "%d  %s  %q  %q  %.12s", i+1, s.Created.UTC().Format("2006-01-02 15:04:05"), s.Host, s.Job, s.ID)
			if s.OmittedEntries() > 0 {
				fmt.Fprint(p.out, "  PARTIAL")
			}
			if s.ChangeAlert != "" {
				fmt.Fprint(p.out, "  CHANGE ALERT")
			}
			fmt.Fprintln(p.out)
		}
		label := "Point number"
		if end < len(points) {
			label += ", n for next"
		}
		if start > 0 {
			label += ", p for previous"
		}
		answer, err := p.ask(label+", q to cancel", "")
		if err != nil {
			return nil, err
		}
		switch strings.ToLower(answer) {
		case "q":
			return nil, nil
		case "n":
			if end < len(points) {
				start = end
				continue
			}
		case "p":
			if start > 0 {
				start -= page
				continue
			}
		default:
			if n, e := strconv.Atoi(answer); e == nil && n > start && n <= end {
				return &points[n-1], nil
			}
		}
		fmt.Fprintln(p.out, "Choose a number shown on this page.")
	}
}
