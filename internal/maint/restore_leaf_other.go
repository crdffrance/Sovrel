//go:build !windows && (!linux || (!amd64 && !arm64))

package maint

import (
	"context"
	"os"
	"sovrel.local/sovrel/internal/model"
)

func (*blockReader) planLeaves(context.Context, *restoreState, []string, map[string]string, map[string]*model.Entry) (map[string]*restoreLeaf, int, error) {
	return nil, 0, nil
}
func (*blockReader) recoverLeaf(context.Context, *os.File, *restoreState, string, []string, map[string]*model.Entry) error {
	return nil
}
func (*blockReader) publishLeaves(context.Context, *restoreState, []string, map[string]*restoreLeaf, map[string]*model.Entry, *restoreProgress) error {
	return nil
}
