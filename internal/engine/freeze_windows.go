package engine

import (
	"context"
	"errors"
	"fmt"
	vss "github.com/SmithOperatingSolutions/go-vss"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/model"
	"strings"
)

// Resolve all roots before freezing. Use a single transient set so multiple
// local drives are captured together. Never follow a mount into a live tree.
func snapshotSources(ctx context.Context, roots []model.Root) ([]model.Root, func(context.Context) error, func() error, error) {
	frozen := append([]model.Root(nil), roots...)
	var volumes []string
	seen := map[string]bool{}
	for i, r := range frozen {
		path, err := filepath.EvalSymlinks(r.Path)
		if err != nil {
			return nil, nil, nil, err
		}
		drive := filepath.VolumeName(path)
		if len(drive) != 2 || !filepath.IsAbs(path) {
			return nil, nil, nil, errors.New("VSS requires a local drive")
		}
		volume := strings.ToUpper(drive) + "\\"
		p, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return nil, nil, nil, err
		}
		var buf [32768]uint16
		if err = windows.GetVolumePathName(p, &buf[0], uint32(len(buf))); err != nil {
			return nil, nil, nil, err
		}
		if !strings.EqualFold(windows.UTF16ToString(buf[:]), volume) {
			return nil, nil, nil, errors.New("nested mount points require a separate drive letter")
		}
		if !seen[volume] {
			volumes = append(volumes, volume)
			seen[volume] = true
		}
		frozen[i].OriginalPath = path
	}
	set, err := vss.CreateSet(ctx, volumes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create VSS set: %w", err)
	}
	fail := func(e error) ([]model.Root, func(context.Context) error, func() error, error) {
		return nil, nil, nil, errors.Join(e, set.Close())
	}
	if len(set.Degraded()) > 0 {
		return fail(errors.New("VSS writer failure"))
	}
	for i, r := range frozen {
		shadow := set.ForVolume(strings.ToUpper(r.OriginalPath[:2]) + "\\")
		if shadow == nil || shadow.DeviceObject == "" {
			return fail(errors.New("missing VSS volume"))
		}
		frozen[i].Path = shadow.DeviceObject + r.OriginalPath[2:]
		root, err := os.OpenRoot(frozen[i].Path)
		if err != nil {
			return fail(err)
		}
		root.Close()
	}
	return frozen, set.Verify, set.Close, nil
}
