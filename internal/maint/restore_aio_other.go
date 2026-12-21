//go:build !windows && (!linux || (!amd64 && !arm64))

package maint

import (
	"context"
	"errors"
	"os"
)

func newFileSync(int) fileSyncer { return nil }

func supportsSyncGroups(*restoreState) bool { return false }

func (r *blockReader) stageAnonymous(context.Context, *os.File, restoreFile) (pendingFile, error) {
	return pendingFile{}, errNamedStage
}
func publishAnonymous(_ *os.File, out *os.File, _ string) error {
	return errors.Join(errNamedStage, out.Close())
}
