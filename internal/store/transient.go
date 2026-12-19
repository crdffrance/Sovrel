package store

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"syscall"
)

// Transient classifies transport failures separately from authentication,
// permissions, conditional conflicts and corrupt authenticated payloads.
func Transient(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var status interface{ HTTPStatusCode() int }
	if errors.As(err, &status) && status.HTTPStatusCode() != 0 {
		switch status.HTTPStatusCode() {
		case 408, 429, 500, 502, 503, 504:
			return true
		default:
			return false
		}
	}
	var network net.Error
	return IsSMBConnectionError(err) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		(errors.As(err, &network) && network.Timeout())
}

// Operational failures abort verification without declaring content corruption.
func Operational(err error) bool {
	var status interface{ HTTPStatusCode() int }
	return Transient(err) || errors.Is(err, context.Canceled) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.EROFS) || (errors.As(err, &status) && (status.HTTPStatusCode() == 401 || status.HTTPStatusCode() == 403))
}
