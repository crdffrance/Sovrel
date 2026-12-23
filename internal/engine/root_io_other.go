//go:build !linux

package engine

import (
	"context"
	"os"
)

type sourceAnchor struct{}

func pinSource(*os.Root) *sourceAnchor                   { return nil }
func (*sourceAnchor) close()                             {}
func (i sourceItem) openForRead() (*os.File, error)      { return openSource(i.Root, i.Rel) }
func (i sourceItem) statAfterRead() (os.FileInfo, error) { return i.Root.Lstat(i.Rel) }
func (i sourceItem) readAnchored(context.Context, fileStamp) ([]byte, bool, error) {
	return nil, false, nil
}
