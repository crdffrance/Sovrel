// Package capture produces mandatory, bounded-memory streams for the regular
// backup engine. There is deliberately no command or shell field in the YAML.
package capture

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/model"
)

var volumeName = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{1,127}$")

func Validate(c model.Capture) error {
	switch c.Kind {
	case "inventory":
		if c.Source != "" {
			return errors.New("inventory takes no source")
		}
	case "image":
		if !filepath.IsAbs(c.Source) || c.Source != filepath.Clean(c.Source) || !slices.Contains([]string{".raw", ".img", ".qcow2", ".vhdx", ".vdi", ".vma"}, strings.ToLower(filepath.Ext(c.Source))) {
			return errors.New("choose an absolute path to a standalone offline image")
		}
	case "docker-volume":
		if !volumeName.MatchString(c.Source) {
			return errors.New("invalid Docker volume name")
		}
	case "proxmox-vm":
		id, e := strconv.ParseUint(c.Source, 10, 32)
		if e != nil || id < 100 || id > 999999999 || strconv.FormatUint(id, 10) != c.Source {
			return errors.New("invalid Proxmox VM identifier")
		}
	default:
		return errors.New("choose inventory, image, docker-volume or proxmox-vm")
	}
	return nil
}

// The process must exit successfully after EOF. A partial export can upload
// uncommitted chunks, but the engine will never publish a restore point.
func pipe(ctx context.Context, tool string, args []string, name string, magic []byte, consume func(string, io.Reader) error) error {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, tool, args...)
	output, e := cmd.StdoutPipe()
	if e != nil {
		return e
	}
	if e = cmd.Start(); e != nil {
		return e
	}
	reader := bufio.NewReader(output)
	if len(magic) > 0 {
		head, err := reader.Peek(len(magic))
		if err != nil || !bytes.Equal(head, magic) {
			e = errors.New("unexpected archive format")
		}
	}
	if e == nil {
		e = consume(name, reader)
	}
	if e == nil {
		if _, err := reader.ReadByte(); err != io.EOF {
			e = errors.New("incomplete export read")
		}
	}
	if e != nil {
		cancel()
		_ = output.Close()
	}
	exit := cmd.Wait()
	return errors.Join(e, exit, ctx.Err())
}

func Stream(ctx context.Context, c model.Capture, consume func(string, io.Reader) error) error {
	if err := Validate(c); err != nil {
		return err
	}
	switch c.Kind {
	case "inventory":
		apps, err := applications(ctx)
		if err != nil {
			return err
		}
		slices.Sort(apps)
		now := time.Now()
		zone, offset := now.Zone()
		inventory := struct {
			Format, OS, Architecture, TimeZone string
			UTCOffsetSeconds                   int
			Applications                       []string
		}{"sovrel-inventory-v1", runtime.GOOS, runtime.GOARCH, zone, offset, slices.Compact(apps)}
		data, e := json.MarshalIndent(inventory, "", "  ")
		if e != nil {
			return e
		}
		return consume("inventory.json", bytes.NewReader(append(data, '\n')))
	case "proxmox-vm":
		if runtime.GOOS != "linux" {
			return errors.New("run Proxmox captures on the hypervisor")
		}
		if info, err := os.Stat("/etc/pve/qemu-server/" + c.Source + ".conf"); err != nil || !info.Mode().IsRegular() {
			return errors.New("local Proxmox VM configuration not found")
		}
		return pipe(ctx, "/usr/bin/vzdump", []string{c.Source, "--mode", "snapshot", "--stdout", "--compress", "zstd"}, "vzdump-qemu-"+c.Source+".vma.zst", []byte{0x28, 0xb5, 0x2f, 0xfd}, consume)
	case "docker-volume":
		tool := "/usr/bin/docker"
		if runtime.GOOS == "darwin" {
			tool = "/usr/local/bin/docker"
			if os.Geteuid() == 0 {
				return errors.New("use Docker from a personal macOS plan")
			}
		}
		if runtime.GOOS == "windows" {
			return errors.New("run volume jobs on a Linux Docker host or in a personal macOS plan")
		}
		identity := func() (string, error) {
			info, e := exec.CommandContext(ctx, tool, "volume", "inspect", "--format", "{{.Driver}} {{.CreatedAt}} {{.Mountpoint}}", c.Source).Output()
			if e != nil || !bytes.HasPrefix(info, []byte("local ")) {
				return "", errors.New("local Docker volume unavailable")
			}
			running, e := exec.CommandContext(ctx, tool, "ps", "--quiet", "--filter", "volume="+c.Source).Output()
			if e != nil || len(bytes.TrimSpace(running)) != 0 {
				return "", errors.New("cannot confirm the volume is idle. Stop writers before backup")
			}
			return string(info), nil
		}
		before, e := identity()
		if e != nil {
			return e
		}
		args := []string{"run", "--rm", "--pull=never", "--network=none", "--read-only", "--cap-drop=ALL", "--cap-add=DAC_OVERRIDE", "--security-opt=no-new-privileges", "--mount", "type=volume,source=" + c.Source + ",target=/source,readonly,volume-nocopy", "--entrypoint", "/bin/tar", "debian:bookworm-slim", "--numeric-owner", "--acls", "--xattrs", "-C", "/source", "-cf", "-", "."}
		if err := pipe(ctx, tool, args, "volume.tar", nil, consume); err != nil {
			return fmt.Errorf("Docker archive failed (requires local debian:bookworm-slim): %w", err)
		}
		after, e := identity()
		if e != nil {
			return e
		}
		if before != after {
			return errors.New("Docker volume changed during capture")
		}
		return nil
	}
	return errors.New("expected a stream source")
}
