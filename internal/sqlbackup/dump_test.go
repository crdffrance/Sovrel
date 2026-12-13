package sqlbackup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"sovrel.local/sovrel/internal/model"
)

func TestDumpUsesSocketWithoutAClientConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell fixtures")
	}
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
					script += "printf '%s\\n' '-- Retrieving table structure for table example...' >&2\nprintf 'SELECT 1;\\n'\n"
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("SOVREL_SQL_TEST_LOG", logs)
			job := model.Job{Database: &model.Database{Engine: engine, Name: "application"}}
			var dump string
			var progress []string
			callbacks := Progress{
				Started: func() { progress = append(progress, "started") },
				Table:   func(table string) { progress = append(progress, table) },
				Exported: func(elapsed time.Duration) {
					if elapsed <= 0 {
						t.Errorf("invalid export duration %s", elapsed)
					}
					progress = append(progress, "exported")
				},
			}
			if err := Dump(context.Background(), nil, job, callbacks, func(r io.Reader, _ time.Time) error {
				b, err := io.ReadAll(r)
				dump = string(b)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if dump != "SELECT 1;\n" {
				t.Fatalf("unexpected dump: %q", dump)
			}
			if !slices.Equal(progress, []string{"started", "example", "exported"}) {
				t.Fatalf("unexpected export progress: %q", progress)
			}
			for _, name := range []string{client, tool} {
				data, err := os.ReadFile(filepath.Join(logs, name))
				if err != nil {
					t.Fatal(err)
				}
				args := strings.Fields(string(data))
				if slices.Contains(args, "--verbose") != (name == tool) {
					t.Fatalf("unexpected verbosity of %s: %q", name, args)
				}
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

func TestStagedDumpConsumesOnlySuccessfulExports(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell fixtures")
	}
	for _, scenario := range []struct {
		name, mode, toolScript string
		timeout                time.Duration
		failure                string
	}{
		{"locked-complete", model.SQLLocked, "printf 'SELECT 1;\\n'\nprintf done > \"$SOVREL_SQL_TEST_DONE\"\n", 5 * time.Second, ""},
		{"locked-failed", model.SQLLocked, "printf 'partial SQL\\n'\nexit 1\n", 5 * time.Second, "dump discarded"},
		{"locked-timed-out", model.SQLLocked, "exec sleep 5\n", 200 * time.Millisecond, "locked export exceeded"},
		{"best-effort-complete", model.SQLBestEffort, "printf 'SELECT 1;\n'\nprintf done > \"$SOVREL_SQL_TEST_DONE\"\n", 0, ""},
		{"best-effort-failed", model.SQLBestEffort, "printf 'partial SQL\n'\nexit 1\n", 0, "dump discarded"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			dir := t.TempDir()
			done := filepath.Join(dir, "client-exited")
			t.Setenv("SOVREL_SQL_TEST_DONE", done)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			for name, script := range map[string]string{
				"mariadb":      "exit 0\n",
				"mariadb-dump": "printf '%s\\n' \"$@\" > \"$SOVREL_SQL_TEST_DONE.args\"\n" + scenario.toolScript,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			job := model.Job{Database: &model.Database{Engine: "mariadb", Name: "application", Consistency: scenario.mode, LockTimeout: scenario.timeout}}
			consumed := false
			exported := false
			progress := Progress{Exported: func(time.Duration) { exported = true }}
			stage := testStage(t, dir)
			err := Dump(t.Context(), stage, job, progress, func(r io.Reader, _ time.Time) error {
				consumed = true
				if !exported {
					t.Error("staged dump reached the consumer before export completed")
				}
				if _, err := os.Stat(done); err != nil {
					return err
				}
				dump, err := io.ReadAll(r)
				if err == nil && string(dump) != "SELECT 1;\n" {
					t.Errorf("unexpected staged SQL: %q", dump)
				}
				return err
			})
			if scenario.failure == "" {
				if err != nil || !consumed {
					t.Fatalf("complete export was not consumed: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), scenario.failure) || consumed || exported {
				t.Fatalf("failed export unexpectedly reached the consumer: %v, consumed=%v", err, consumed)
			}
			if scenario.name == "locked-timed-out" {
				// The deadline can interrupt the fixture before it finishes
				// writing its arguments. The other cases check both flag sets.
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expected a deadline error, got %v", err)
				}
			} else {
				args, err := os.ReadFile(done + ".args")
				if err != nil {
					t.Fatal(err)
				}
				flags := strings.Fields(string(args))
				locked := scenario.mode == model.SQLLocked
				if slices.Contains(flags, "--lock-all-tables") != locked ||
					slices.Contains(flags, "--single-transaction") == locked ||
					slices.Contains(flags, "--skip-lock-tables") == locked ||
					!slices.Contains(flags, "--skip-force") {
					t.Fatalf("unexpected dump flags: %q", flags)
				}
			}
			matches, err := filepath.Glob(filepath.Join(dir, ".sovrel-sql-*"))
			if err != nil || len(matches) > 0 {
				t.Fatalf("staging files after export: %v (%v)", matches, err)
			}
		})
	}
}
