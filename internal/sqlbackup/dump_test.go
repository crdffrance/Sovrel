package sqlbackup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestDumpUsesSocketWithoutAClientConfig(t *testing.T) {
	for _, engine := range []string{"mariadb", "mysql"} {
		t.Run(engine, func(t *testing.T) {
			dir := t.TempDir()
			logs := filepath.Join(dir, "logs")
			if err := os.Mkdir(logs, 0700); err != nil {
				t.Fatal(err)
			}
			client, tool := "mysql", "mysqldump"
			if engine == "mariadb" {
				client, tool = "mariadb", "mariadb-dump"
			}
			for _, name := range []string{client, tool} {
				script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$SOVREL_SQL_TEST_LOG/" + name + "\"\n"
				if name == tool {
					script += "printf 'SELECT 1;\\n'\n"
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("SOVREL_SQL_TEST_LOG", logs)
			job := model.Job{Database: &model.Database{Engine: engine, Name: "application"}}
			var dump string
			if err := Dump(context.Background(), job, func(r io.Reader) error {
				b, err := io.ReadAll(r)
				dump = string(b)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if dump != "SELECT 1;\n" {
				t.Fatalf("unexpected dump: %q", dump)
			}
			for _, name := range []string{client, tool} {
				data, err := os.ReadFile(filepath.Join(logs, name))
				if err != nil {
					t.Fatal(err)
				}
				args := strings.Fields(string(data))
				if len(args) < 4 || args[0] != "--no-defaults" || !slices.Contains(args, "--protocol=socket") || !slices.Contains(args, "--host=localhost") || !slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "--user=") }) {
					t.Fatalf("%s did not use an isolated local socket: %q", name, args)
				}
				if engine == "mysql" && !slices.Contains(args, "--no-login-paths") {
					t.Fatalf("%s could read a stored login path: %q", name, args)
				}
			}
		})
	}
}
