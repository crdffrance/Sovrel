package sqlbackup

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
)

// A separate descriptor follows the encrypted inode, including across rename.
// The producer never waits for the network. A transfer failure leaves the
// complete authenticated stage resumable. Only the producer can publish it.
func (s *Stage) pipeline(ctx context.Context, start time.Time, export func(io.Writer) error, consume func(io.Reader, time.Time) error, exported func()) error {
	ready := make(chan *os.File, 1)
	written := make(chan struct{}, 1)
	done := make(chan struct{})
	var captureErr error
	go func() {
		defer close(done)
		defer close(ready)
		captureErr = s.captureTo(ctx, start, export, written, func(out *os.File) error {
			in, err := s.dir.Open(s.name + ".tmp")
			if err != nil {
				return err
			}
			a, e1 := out.Stat()
			b, e2 := in.Stat()
			if e1 != nil || e2 != nil || !os.SameFile(a, b) {
				in.Close()
				return errors.New("SQL staging file changed while opening")
			}
			ready <- in
			return nil
		})
		if captureErr == nil && exported != nil {
			exported()
		}
	}()
	var transferErr error
	if in := <-ready; in != nil {
		defer in.Close()
		stream := &growingFile{ctx: ctx, f: in, done: done, written: written}
		transferErr = s.decode(ctx, stream, consume, false)
	}
	<-done
	return errors.Join(captureErr, transferErr)
}

type growingFile struct {
	ctx     context.Context
	f       *os.File
	done    <-chan struct{}
	written <-chan struct{}
}

func (r *growingFile) Read(p []byte) (int, error) {
	for {
		n, err := r.f.Read(p)
		if n != 0 || err != io.EOF {
			return n, err
		}
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case <-r.done:
			// Publication could have raced with the previous EOF.
			return r.f.Read(p)
		case <-r.written:
		}
	}
}
