package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/sqlbackup"
	"time"
)

func runReplay(ctx context.Context, args []string, out, log io.Writer) error {
	flags := flag.NewFlagSet("database replay", flag.ContinueOnError)
	flags.SetOutput(log)
	from := flags.String("from", "", "restored database archive directory")
	name := flags.String("to", "", "new private SQL file")
	cutoff := flags.String("until", "", "exclusive event cutoff (RFC3339)")
	latest := flags.Bool("latest-closed", false, "include all closed binary logs")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*from) || !filepath.IsAbs(*name) || (*latest == (*cutoff != "")) {
		return errors.New("use database replay --from DIR --to FILE with either --until RFC3339 or --latest-closed")
	}
	var until time.Time
	var err error
	if *cutoff != "" {
		until, err = time.Parse(time.RFC3339, *cutoff)
		if err != nil || until.IsZero() {
			return errors.New("use RFC3339 with an explicit time zone")
		}
	}
	if _, e := os.Lstat(*name); e == nil {
		return os.ErrExist
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	file, err := os.CreateTemp(filepath.Dir(*name), ".sovrel-replay-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err = privatefile.RestrictOpen(file, 0600); err != nil {
		return err
	}
	if err = sqlbackup.Replay(ctx, *from, until, file); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Link(file.Name(), *name); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Recovery SQL saved. Import it only in an isolated replacement instance. No database was modified.")
	return err
}
