// Package filelock provides nonblocking local locks for agent and update state.
package filelock

import "errors"

var ErrBusy = errors.New("file is locked by another process")
