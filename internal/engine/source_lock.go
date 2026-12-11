package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// ErrSourceFileLocked is returned when another application keeps a source entry
// locked through the bounded read retries.
var ErrSourceFileLocked = errors.New("source file or folder locked by another application")

var (
	errSourceChanged  = errors.New("file changed or was replaced during backup")
	errSourceEncoding = errors.New("non-UTF-8 pathname or link target")
	errOfflineSource  = errors.New("cloud file is not available locally")
)

type sourceIOError struct{ error }

func (e sourceIOError) Unwrap() error { return e.error }

// Repository and cache errors can carry the same OS status as source errors.
// Wrap only operations known to read the selected source.
func sourceFilesystemError(err error) error {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, ErrSourceFileLocked) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return sourceIOError{err}
}

func isSourceEntryIssue(err error) bool {
	var ioError sourceIOError
	return errors.As(err, &ioError) || errors.Is(err, errSourceChanged) || errors.Is(err, errSourceEncoding) ||
		errors.Is(err, errOfflineSource) || errors.Is(err, ErrUnsupportedSourceType)
}

type sourceReader struct {
	ctx  context.Context
	file *os.File
}

func (r sourceReader) Read(buf []byte) (int, error) {
	n, err := retrySourceLock(r.ctx, func() (int, error) {
		n, err := r.file.Read(buf)
		if n > 0 && isSourceFileLock(err) {
			// Return the bytes already read. The next read retries at the
			// current offset so the chunker never receives duplicate bytes.
			err = nil
		}
		return n, err
	})
	return n, sourceFilesystemError(err)
}

func retrySourceLock[T any](ctx context.Context, operation func() (T, error)) (T, error) {
	for attempt := 0; ; attempt++ {
		value, err := operation()
		if !isSourceFileLock(err) {
			return value, err
		}
		if attempt == 3 {
			return value, fmt.Errorf("%w: %w", ErrSourceFileLocked, err)
		}
		delay := time.NewTimer(100 * time.Millisecond << attempt)
		select {
		case <-ctx.Done():
			delay.Stop()
			return value, ctx.Err()
		case <-delay.C:
		}
	}
}
