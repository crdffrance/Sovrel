package capture

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
)

func applications(ctx context.Context) ([]string, error) {
	for _, tool := range [][]string{{"/usr/bin/dpkg-query", "-W", "-f=${db:Status-Abbrev}\t${binary:Package}\t${Version}\n"}, {"/usr/bin/rpm", "-qa"}, {"/sbin/apk", "info", "-v"}} {
		if _, err := os.Stat(tool[0]); err != nil {
			continue
		}
		out, err := exec.CommandContext(ctx, tool[0], tool[1:]...).Output()
		if err != nil {
			return nil, err
		}
		var apps []string
		for _, line := range strings.Split(string(out), "\n") {
			if tool[0] == "/usr/bin/dpkg-query" {
				status, info, ok := strings.Cut(line, "\t")
				if !ok || len(status) < 2 || status[1] != 'i' {
					continue
				}
				line = info
			}
			if line != "" {
				apps = append(apps, line)
			}
		}
		return apps, nil
	}
	return nil, errors.New("inventory requires dpkg-query, rpm or apk")
}
