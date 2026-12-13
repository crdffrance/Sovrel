//go:build !windows

package app

import (
	"context"
	"errors"
	"io"
)

func secureAgentProfile(_ context.Context, _ string, _ io.Writer) error {
	return errors.New("agent secure is available for installed Windows profiles only")
}
