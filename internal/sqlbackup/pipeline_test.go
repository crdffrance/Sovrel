//go:build !windows

package sqlbackup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestSQLPipeline(t *testing.T) {
	for _, mode := range []string{"normal", "network", "export"} {
		t.Run(mode, func(t *testing.T) {
			s := testStage(t, t.TempDir())
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			first := make(chan struct{})
			body := bytes.Repeat([]byte("exported records!"), stageBlock/4)
			fault := errors.New(mode)
			start := time.Now().UTC()
			export := func(w io.Writer) error {
				if _, err := w.Write(body[:stageBlock]); err != nil {
					return err
				}
				select {
				case <-first:
				case <-ctx.Done():
					return ctx.Err()
				}
				if mode == "export" {
					return fault
				}
				_, err := w.Write(body[stageBlock:])
				return err
			}
			check := func(r io.Reader, d time.Time) error {
				got, err := io.ReadAll(r)
				if err != nil {
					return err
				}
				if !start.Equal(d) || !bytes.Equal(got, body) {
					return errors.New("corrupt export")
				}
				return nil
			}
			err := s.pipeline(ctx, start, export, func(r io.Reader, d time.Time) error {
				b := make([]byte, stageBlock)
				if _, err := io.ReadFull(r, b); err != nil {
					return err
				}
				close(first)
				if mode == "network" {
					return fault
				}
				return check(io.MultiReader(bytes.NewReader(b), r), d)
			}, nil)
			if mode == "normal" && err != nil || mode != "normal" && !errors.Is(err, fault) {
				t.Fatal(err)
			}
			pending, err := s.Pending()
			if err != nil || pending != (mode != "export") {
				t.Fatal(pending, err)
			}
			if pending {
				if err := s.Read(ctx, check); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
