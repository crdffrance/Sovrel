package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestUninstallHelperCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		want        []string
	}{
		{"older", "Usage: uninstall [--purge-local --yes]", nil},
		{"current", "Usage: uninstall [--keep-data]", []string{"--keep-data"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			helper := filepath.Join(t.TempDir(), "uninstall")
			script := "#!/bin/sh\nprintf '%s\\n' '" + tc.usage + "'\n"
			if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			got, err := uninstallHelperArgs(t.Context(), helper, true, false)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("keep data arguments: %v, %v", got, err)
			}
			got, err = uninstallHelperArgs(context.Background(), helper, false, false)
			if err != nil || !reflect.DeepEqual(got, []string{"--purge-local", "--yes"}) {
				t.Fatalf("purge arguments: %v, %v", got, err)
			}
		})
	}
}

func TestUninstallScriptsRemoveLocalState(t *testing.T) {
	for _, platform := range []string{"linux", "dsm"} {
		for _, scenario := range []struct {
			name string
			args []string
			keep bool
		}{
			{"remove", nil, false},
			{"legacy", []string{"--purge-local", "--yes"}, false},
			{"keep", []string{"--keep-data"}, true},
		} {
			t.Run(platform+"/"+scenario.name, func(t *testing.T) {
				root := t.TempDir()
				binDir := filepath.Join(root, "test-bin")
				original, err := os.ReadFile(filepath.Join("..", "..", "packaging", "uninstall-"+platform+".sh"))
				if err != nil {
					t.Fatal(err)
				}
				var paths []string
				var old []string
				if platform == "linux" {
					old = []string{"/etc/sovrel", "/var/lib/sovrel", "/root/sovrel-recovery-kit", "/usr/local/bin/sovrel", "/usr/local/sbin/sovrel-uninstall", "/etc/systemd/system", "/run/systemd/system"}
					paths = []string{"etc/sovrel/config.yaml", "etc/sovrel/secret", "etc/sovrel/recovery-public.json", "var/lib/sovrel/vault.json", "var/lib/sovrel/cache/state", "var/lib/sovrel/repository/object", "root/sovrel-recovery-kit/private.json", "root/sovrel-recovery-kit/public.json", "root/sovrel-recovery-kit/fingerprint.txt", "usr/local/bin/sovrel", "usr/local/sbin/sovrel-uninstall"}
				} else {
					old = []string{"/volume1/sovrel-admin", "/volume1/sovrel-repository"}
					paths = []string{"volume1/sovrel-admin/config.yaml", "volume1/sovrel-admin/secret", "volume1/sovrel-admin/vault.json", "volume1/sovrel-admin/cache/state", "volume1/sovrel-admin/recovery-kit/private.json", "volume1/sovrel-admin/bin/sovrel", "volume1/sovrel-admin/uninstall.sh", "volume1/sovrel-repository/object"}
				}
				script := string(original)
				for _, path := range old {
					script = strings.ReplaceAll(script, path, filepath.Join(root, strings.TrimPrefix(path, "/")))
				}
				for _, path := range old {
					if strings.Contains(script, "\""+path) || strings.Contains(script, " "+path) || strings.Contains(script, "="+path) {
						t.Fatalf("unsafe real path remained in test script: %s", path)
					}
				}
				for _, path := range paths {
					name := filepath.Join(root, path)
					if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				scriptPath := filepath.Join(root, "uninstall-test.sh")
				// The installed script uses a fixed system PATH. Redirect it only
				// in this disposable fixture to the simulated service commands.
				script = strings.Replace(script, "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "PATH="+binDir+":/usr/sbin:/usr/bin:/sbin:/bin", 1)
				if err := os.WriteFile(scriptPath, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(binDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(binDir, "id"), []byte("#!/bin/sh\necho 0\n"), 0700); err != nil {
					t.Fatal(err)
				}
				args := append([]string{scriptPath}, scenario.args...)
				command := exec.Command("sh", args...)
				command.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"))
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("uninstall failed: %v\n%s", err, output)
				}
				for _, path := range paths {
					name := filepath.Join(root, path)
					_, err := os.Lstat(name)
					binary := strings.HasSuffix(path, "/sovrel") || strings.HasSuffix(path, "/sovrel-uninstall") || strings.HasSuffix(path, "/uninstall.sh")
					wantPresent := scenario.keep && !binary
					if wantPresent && err != nil {
						t.Fatalf("%s should be retained: %v", path, err)
					}
					if !wantPresent && !os.IsNotExist(err) {
						t.Fatalf("%s should be removed: %v", path, err)
					}
				}
			})
		}
	}
}

func TestLinuxUninstallStopsBeforeRemovingRunningService(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "test-bin")
	original, err := os.ReadFile(filepath.Join("..", "..", "packaging", "uninstall-linux.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(original)
	for _, path := range []string{"/etc/sovrel", "/var/lib/sovrel", "/root/sovrel-recovery-kit", "/usr/local/bin/sovrel", "/usr/local/sbin/sovrel-uninstall", "/etc/systemd/system", "/run/systemd/system"} {
		script = strings.ReplaceAll(script, path, filepath.Join(root, strings.TrimPrefix(path, "/")))
	}
	for _, path := range []string{"etc/sovrel/secret", "usr/local/bin/sovrel"} {
		name := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "run/systemd/system"), 0700); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(root, "uninstall-test.sh")
	script = strings.Replace(script, "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "PATH="+binDir+":/usr/sbin:/usr/bin:/sbin:/bin", 1)
	if err := os.WriteFile(scriptPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"id":        "#!/bin/sh\necho 0\n",
		"systemctl": "#!/bin/sh\ncase \"$1\" in is-active) exit 0 ;; *) exit 1 ;; esac\n",
	} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command("sh", scriptPath)
	command.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"))
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "is still running") {
		t.Fatalf("expected active service refusal, got %v: %s", err, output)
	}
	for _, path := range []string{"etc/sovrel/secret", "usr/local/bin/sovrel"} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Fatalf("uninstaller removed %s while service was running: %v", path, err)
		}
	}
}
