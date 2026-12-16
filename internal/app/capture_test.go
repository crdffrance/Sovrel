package app

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
	"strings"
	"testing"
)

func TestCaptureRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := func(s string) string { return filepath.Join(dir, s) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string, b []byte) {
		must(os.WriteFile(p(name), b, 0600))
		must(privatefile.Restrict(p(name), 0600))
	}
	write("secret", bytes.Repeat([]byte{7}, 32))
	must(vault.Keygen(p("private"), p("public")))
	file := p("config.yaml")
	write("config.yaml", []byte(fmt.Sprintf("host: test\nrepository: {local_path: %q}\nlocal_vault: %q\nsecret_file: %q\nrecovery_public_key: %q\ncache_dir: %q\nbackups: []\n", p("repo"), p("vault"), p("secret"), p("public"), p("cache"))))
	var out bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		return Run(t.Context(), append([]string{"--config", file}, args...), &out, io.Discard)
	}
	must(run("init"))
	input := bytes.Repeat([]byte("disposable image"), 180000)
	write("offline.img", input)
	must(run("capture", "add", "guest", "image", p("offline.img")))
	if run("capture", "add", "guest", "inventory") == nil || run("capture", "add", "bad", "image", "relative.img") == nil || run("capture", "add", "bad", "docker-volume", "-invalid") == nil {
		t.Fatal("unsafe or duplicate capture accepted")
	}
	must(run("capture", "list"))
	if !strings.Contains(out.String(), "guest") {
		t.Fatal("job absent")
	}
	must(run("backup", "--all", "--dry-run"))
	must(run("backup", "--all"))
	must(run("verify", "--full", "--restore-test"))
	must(run("verify", "--restore-drill"))
	must(run("restore", "latest", "--to", p("output")))
	actual, err := os.ReadFile(p("output/disk.img"))
	must(err)
	if !bytes.Equal(actual, input) {
		t.Fatal("image differs")
	}
	must(os.Rename(p("offline.img"), p("moved.img")))
	if run("backup", "guest") == nil {
		t.Fatal("missing image accepted")
	}
	must(run("snapshots"))
	if strings.Count(strings.TrimSpace(out.String()), "\n") != 0 || !strings.Contains(out.String(), "guest") {
		t.Fatal(out.String())
	}
	must(run("capture", "remove", "guest"))
	if os.Getenv("SOVREL_TEST_INVENTORY") == "1" {
		must(run("capture", "add", "packages", "inventory"))
		must(run("backup", "packages"))
		must(run("restore", "latest", "--to", p("packages")))
		schedule, err := os.ReadFile(p("packages/schedule.yaml"))
		must(err)
		if bytes.Contains(schedule, []byte(dir)) || bytes.Contains(schedule, []byte("secret")) {
			t.Fatal("inventory exported private settings")
		}
		must(run("template", "import", p("packages/schedule.yaml")))
		data, e := os.ReadFile(p("packages/inventory.json"))
		must(e)
		if !bytes.Contains(data, []byte("sovrel-inventory-v1")) {
			t.Fatal("wrong inventory format")
		}
	}
}
