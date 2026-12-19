//go:build linux

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/vault"
)

const systemPlan = "/etc/sovrel/config.yaml"
const systemState = "/var/lib/sovrel"

type agentPermission struct {
	path     string
	info     os.FileInfo
	uid, gid int
}

// Inventory without following links. An administrator must review and own
// every plan before it can ever select files for a privileged backup.
func migrationInventory(dir string, legacy int) ([]agentPermission, error) {
	var changes []agentPermission
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		uid := int(st.Uid)
		if (!info.IsDir() && (!info.Mode().IsRegular() || st.Nlink != 1)) || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 {
			return fmt.Errorf("unsafe permissions, link or special file at %q", path)
		}
		if uid != 0 && (uid != legacy || linuxSystemConfigPath(path)) {
			return fmt.Errorf("unexpected owner of %q, review the profile as root", path)
		}
		var sx unix.Statx_t
		if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS, &sx); err != nil {
			return err
		}
		if sx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0 || sx.Ino != st.Ino {
			return fmt.Errorf("mount or changed path in agent profile: %q", path)
		}
		if info.IsDir() {
			if _, err := unix.Lgetxattr(path, "system.posix_acl_default", nil); err == nil || (!errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP)) {
				return fmt.Errorf("review default ACL on %q before migrating", path)
			}
		}
		if uid == 0 && st.Gid == 0 {
			return nil
		}
		if _, err := unix.Lgetxattr(path, "system.posix_acl_access", nil); err == nil || (!errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP)) {
			return fmt.Errorf("review custom ACL on %q before migrating", path)
		}
		changes = append(changes, agentPermission{path, info, uid, int(st.Gid)})
		return nil
	})
	return changes, err
}

// Parents are secured first and restored last. Refuse a changed inode and
// change only the open descriptor, never a path that may have been replaced.
func (m agentPermission) change(undo bool) error {
	fd, err := unix.Openat2(unix.AT_FDCWD, m.path, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_NOCTTY,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), m.path)
	defer f.Close()
	now, err := f.Stat()
	if err != nil {
		return err
	}
	st := now.Sys().(*syscall.Stat_t)
	if !os.SameFile(m.info, now) || (!now.IsDir() && st.Nlink != 1) {
		return errors.New("profile changed during migration")
	}
	if undo {
		if err := f.Chmod(m.info.Mode().Perm()); err != nil {
			return err
		}
		return f.Chown(m.uid, m.gid)
	}
	if int(st.Uid) != m.uid || int(st.Gid) != m.gid || now.Mode() != m.info.Mode() || !now.ModTime().Equal(m.info.ModTime()) {
		return errors.New("profile changed since inspection")
	}
	if err := f.Chown(0, 0); err != nil {
		return err
	}
	mode := os.FileMode(0600)
	if now.IsDir() {
		mode = 0700
	}
	if err := f.Chmod(mode); err != nil {
		return errors.Join(err, f.Chown(m.uid, m.gid))
	}
	return nil
}

func migratePermissions(changes []agentPermission, finish func() error) (err error) {
	n := 0
	defer func() {
		if err == nil {
			return
		}
		for i := n - 1; i >= 0; i-- {
			if undo := changes[i].change(true); undo != nil {
				err = errors.Join(err, fmt.Errorf("rollback %q: %w", changes[i].path, undo))
			}
		}
	}()
	for _, m := range changes {
		if err = m.change(false); err != nil {
			return fmt.Errorf("migrate %q: %w", m.path, err)
		}
		n++
	}
	return finish()
}

func migrationIdle(ctx context.Context, legacy int) error {
	output, err := exec.CommandContext(ctx, linuxSystemctlPath, "show", "-p", "ActiveState", "--value", "sovrel-daemon.service").Output()
	if err != nil {
		return err
	}
	if state := strings.TrimSpace(string(output)); state != "inactive" && state != "failed" {
		return fmt.Errorf("agent is %s. Wait for operations to finish, then stop sovrel-daemon.service before applying migration", state)
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		path := filepath.Join("/proc", entry.Name())
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		comm, err := os.ReadFile(filepath.Join(path, "comm"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if int(info.Sys().(*syscall.Stat_t).Uid) == legacy || strings.TrimSpace(string(comm)) == "sovrel" {
			return fmt.Errorf("Sovrel or legacy account process %d is still running. Wait for it to finish", pid)
		}
	}
	return nil
}

func migrationUnitOK(unit []byte) bool {
	legacy, _ := linuxAgentUnit("sovrel")
	older := bytes.Replace(legacy, []byte("NoNewPrivileges=true"), []byte("StateDirectory=sovrel\nStateDirectoryMode=0700\nNoNewPrivileges=true"), 1)
	return bytes.Equal(unit, legacy) || bytes.Equal(unit, older) || bytes.Equal(unit, daemonUnit)
}

func migrateAgent(ctx context.Context, configPath string, args []string, out io.Writer) error {
	if len(args) > 1 || len(args) == 1 && args[0] != "--apply" && args[0] != "--dry-run" {
		return errors.New("use agent migrate [--dry-run | --apply]")
	}
	apply := len(args) == 1 && args[0] == "--apply"
	if configPath != systemPlan {
		return errors.New("agent migrate requires /etc/sovrel/config.yaml and migrates all system plans")
	}
	if os.Geteuid() != 0 {
		return errors.New("run sudo sovrel agent migrate on the Linux systemd host")
	}
	if err := requireDaemonSystemd(); err != nil {
		return err
	}
	for _, dir := range []string{"/var/lib", "/etc/sovrel", "/etc/systemd/system", "/usr/local/bin"} {
		if err := checkRootControlledPath(dir, true); err != nil {
			return err
		}
	}
	if err := checkSystemAgentPlanAccess(systemPlan, ""); err != nil {
		return err
	}
	if err := checkRootControlledPath(daemonUnitPath, false); err != nil {
		return err
	}
	if _, err := os.Stat("/usr/local/bin/sovrel"); err != nil {
		return err
	}
	original, err := os.ReadFile(daemonUnitPath)
	if err != nil {
		return err
	}
	if !migrationUnitOK(original) {
		return errors.New("review the custom systemd unit before migration; only stock Sovrel units can be migrated")
	}
	u, err := user.Lookup("sovrel")
	if err != nil {
		return err
	}
	legacy, err := strconv.Atoi(u.Uid)
	if err != nil || legacy <= 0 {
		return errors.New("invalid legacy service UID")
	}
	lock, err := os.Open("/etc/sovrel")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("lock agent migration: %w", err)
	}
	var changes []agentPermission
	for _, dir := range []string{"/etc/sovrel", systemState} {
		items, err := migrationInventory(dir, legacy)
		if err != nil {
			return err
		}
		changes = append(changes, items...)
		fmt.Fprintf(out, "%s: %d ownership changes\n", dir, len(items))
	}
	plans, err := ListPlans(systemPlan)
	if err != nil {
		return err
	}
	if len(plans) == 0 {
		return errors.New("no initialized system plans to migrate")
	}
	for _, p := range plans {
		if err := checkRootControlledPath(p.Config, false); err != nil {
			return err
		}
		c, err := readConfig(p.Config)
		if err != nil {
			return err
		}
		if err = validateAgentTasks(c); err != nil {
			return err
		}
		for _, path := range []string{c.SecretFile, c.LocalVault, c.PublicKey, c.CacheDir} {
			if !filepath.IsAbs(path) || filepath.Clean(path) != path || !(strings.HasPrefix(path, "/etc/sovrel/") || strings.HasPrefix(path, systemState+"/")) {
				return fmt.Errorf("plan %s must use standard system paths for its secret, vault, public key and cache", p.Name)
			}
		}
		destinations := []string{c.Repository.LocalPath}
		if c.Replica != nil {
			destinations = append(destinations, c.Replica.LocalPath)
		}
		for _, dest := range destinations {
			if dest != "" && !strings.HasPrefix(filepath.Clean(dest), systemState+"/") {
				if err := privatefile.CheckRootPathForWrite(dest); err != nil {
					return fmt.Errorf("plan %s: review external destination separately: %w", p.Name, err)
				}
			}
		}
		if apply && (len(changes) != 0 || !bytes.Equal(original, daemonUnit)) {
			busy, err := daemonRunning(c.CacheDir)
			if err != nil {
				return err
			}
			if busy {
				return fmt.Errorf("plan %s is running", p.Name)
			}
		}
		fmt.Fprintf(out, "Plan %s: review %s (%d jobs) before enabling root access.\n", p.Name, p.Config, len(c.Jobs))
	}
	drops, err := exec.CommandContext(ctx, linuxSystemctlPath, "show", "-p", "DropInPaths", "--value", "sovrel-daemon.service").Output()
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(drops)) > 0 {
		fmt.Fprintf(out, "Review local systemd overrides (preserved): %s\n", strings.TrimSpace(string(drops)))
	}
	if agentIdentityOverride(drops) {
		if err := checkRootAgentIdentity(ctx); err != nil {
			return err
		}
	}
	if len(changes) == 0 && bytes.Equal(original, daemonUnit) {
		for _, p := range plans {
			if err := checkSystemAgentPlanAccess(systemPlan, p.Config); err != nil {
				return err
			}
		}
		if err := checkRootAgentIdentity(ctx); err != nil {
			return err
		}
		fmt.Fprintln(out, "The system profile is already root-owned. No changes.")
		return nil
	}
	if !apply {
		fmt.Fprintln(out, "Preview only. After all operations finish, stop sovrel-daemon.service and run sudo sovrel agent migrate --apply. The service will stay stopped.")
		return nil
	}
	if err := migrationIdle(ctx, legacy); err != nil {
		return err
	}
	err = migratePermissions(changes, func() error {
		for _, p := range plans {
			if err := checkSystemAgentPlanAccess(systemPlan, p.Config); err != nil {
				return err
			}
			c, err := readConfig(p.Config)
			if err != nil {
				return err
			}
			if _, err = vault.Load(c.LocalVault, c.SecretFile); err != nil {
				return fmt.Errorf("validate local vault for %s: %w", p.Name, err)
			}
		}
		if err := migrationIdle(ctx, legacy); err != nil {
			return err
		}
		for _, dir := range []string{"/etc/sovrel", systemState} {
			remains, err := migrationInventory(dir, legacy)
			if err != nil {
				return err
			}
			if len(remains) != 0 {
				return errors.New("system profile changed while migrating")
			}
		}
		current, err := os.ReadFile(daemonUnitPath)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, original) {
			return errors.New("systemd unit changed during migration")
		}
		if _, err := installDaemonUnit("root"); err != nil {
			return err
		}
		if err := reloadRootAgent(ctx); err != nil {
			if rollback := writeDaemonUnit(original); rollback != nil {
				return errors.Join(err, fmt.Errorf("restore original unit: %w", rollback))
			}
			return errors.Join(err, systemctl(context.WithoutCancel(ctx), "daemon-reload"))
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "Migrated and verified the local vaults. Service remains stopped. Run sudo sovrel agent enable --user root, then sudo sovrel agent status.")
	return nil
}

func reloadRootAgent(ctx context.Context) error {
	if err := systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	return checkRootAgentIdentity(ctx)
}

func checkRootAgentIdentity(ctx context.Context) error {
	if err := checkLinuxAgentAccount(ctx, "root"); err != nil {
		return err
	}
	group, err := exec.CommandContext(ctx, linuxSystemctlPath, "show", "-p", "Group", "--value", "sovrel-daemon.service").Output()
	if err != nil {
		return err
	}
	switch strings.TrimSpace(string(group)) {
	case "", "0", "root":
		return nil
	}
	return errors.New("systemd pins a non-root service group; review sovrel-daemon.service overrides")
}
