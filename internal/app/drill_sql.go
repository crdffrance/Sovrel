package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Never use the production socket, client defaults or credentials. Feed the
// restored dump through stdin to a disposable server with no network or binds.
func importDrillSQL(ctx context.Context, engine string, dump io.Reader) (err error) {
	image, client, ping, env := "mariadb:11.8.9", "mariadb", "mariadb-admin", "MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1"
	switch engine {
	case "mysql":
		image, client, ping, env = "mysql:8.4", "mysql", "mysqladmin", "MYSQL_ALLOW_EMPTY_PASSWORD=1"
	case "mariadb":
	default:
		return fmt.Errorf("unsupported SQL drill engine %q", engine)
	}
	binary := "/usr/bin/docker"
	if runtime.GOOS == "darwin" {
		binary = "/usr/local/bin/docker"
	}
	if runtime.GOOS == "windows" {
		binary = `C:\Program Files\Docker\Docker\resources\bin\docker.exe`
	}
	if _, err := os.Stat(binary); err != nil {
		return fmt.Errorf("SQL drill requires local Docker: %w", err)
	}
	name := "sovrel-drill-" + strings.ToLower(rand.Text())
	run := func(ctx context.Context, input io.Reader, args ...string) error {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Stdin = input
		cmd.WaitDelay = 5 * time.Second
		// Do not honor DOCKER_HOST/CONTEXT overrides pointing to another machine.
		cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/local/bin"}
		if runtime.GOOS == "windows" {
			cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"))
		}
		return cmd.Run()
	}
	if err = run(ctx, nil, "run", "--detach", "--rm", "--pull=never", "--network=none", "--name", name, "--security-opt=no-new-privileges", "--pids-limit=512", "-e", env, image, "--skip-networking", "--event-scheduler=OFF", "--local-infile=0"); err != nil {
		return fmt.Errorf("start isolated SQL drill (preload %s): %w", image, err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if e := run(cleanup, nil, "rm", "-f", "-v", name); e != nil {
			err = errors.Join(err, fmt.Errorf("remove SQL drill container %s: %w", name, e))
		}
	}()
	ready, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// The entrypoint runs a separate temporary initializer before exec'ing mysqld.
	for run(ready, nil, "exec", name, "sh", "-c", "grep -Eq '^(mariadbd|mysqld)$' /proc/1/comm && "+ping+" --no-defaults --protocol=socket -uroot ping") != nil {
		select {
		case <-ready.Done():
			return fmt.Errorf("SQL drill startup: %w", ready.Err())
		case <-time.After(time.Second):
		}
	}
	sql := func(input io.Reader, args ...string) error {
		return run(ctx, input, append([]string{"exec", "-i", name, client, "--no-defaults", "--protocol=socket", "--binary-mode", "-uroot"}, args...)...)
	}
	if err = sql(nil, "-e", "CREATE DATABASE sovrel_drill"); err != nil {
		return fmt.Errorf("create drill schema: %w", err)
	}
	if err = sql(dump, "sovrel_drill"); err != nil {
		return fmt.Errorf("import restored dump into %s: %w", image, err)
	}
	if err = run(ctx, nil, "exec", name, map[string]string{"mysql": "mysqlcheck", "mariadb": "mariadb-check"}[client], "--no-defaults", "--protocol=socket", "-uroot", "sovrel_drill"); err != nil {
		return fmt.Errorf("check restored SQL tables: %w", err)
	}
	return nil
}
