package capture

import (
	"context"
	"os"
	"strings"
)

func applications(ctx context.Context) ([]string, error) {
	var apps []string
	for _, dir := range []string{"/Applications", "/System/Applications"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() && strings.HasSuffix(entry.Name(), ".app") {
				apps = append(apps, entry.Name())
			}
		}
	}
	return apps, ctx.Err()
}
