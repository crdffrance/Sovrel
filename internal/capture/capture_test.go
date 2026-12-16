package capture

import (
	"io"
	"runtime"
	"sovrel.local/sovrel/internal/model"
	"strings"
	"testing"
)

func TestCaptureValidation(t *testing.T) {
	for _, c := range []model.Capture{{Kind: "proxmox-vm", Source: "101,102"}, {Kind: "inventory", Source: "unexpected"}, {Kind: "exec"}, {Kind: "image", Source: "/dev/sda"}, {Kind: "docker-volume", Source: "/tmp/input"}} {
		if Validate(c) == nil {
			t.Fatal("invalid source accepted", c)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, command := range []string{"printf partial; exit 1", "printf wrong"} {
		err := pipe(t.Context(), "/bin/sh", []string{"-c", command}, "test", []byte("part"), func(_ string, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e })
		if err == nil {
			t.Fatal("accepted failed stream", strings.Fields(command)[1])
		}
	}
}
