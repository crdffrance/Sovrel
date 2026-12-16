package capture

import (
	"context"
	"errors"
	"golang.org/x/sys/windows/registry"
)

func applications(ctx context.Context) ([]string, error) {
	var apps []string
	for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
		key, err := registry.OpenKey(registry.LOCAL_MACHINE, "SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Uninstall", registry.READ|view)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		names, err := key.ReadSubKeyNames(-1)
		if err != nil {
			key.Close()
			return nil, err
		}
		for _, n := range names {
			sub, e := registry.OpenKey(key, n, registry.QUERY_VALUE|view)
			if errors.Is(e, registry.ErrNotExist) {
				continue
			}
			if e != nil {
				key.Close()
				return nil, e
			}
			name, _, _ := sub.GetStringValue("DisplayName")
			version, _, _ := sub.GetStringValue("DisplayVersion")
			sub.Close()
			if name != "" {
				apps = append(apps, name+"\t"+version)
			}
		}
		key.Close()
	}
	return apps, ctx.Err()
}
