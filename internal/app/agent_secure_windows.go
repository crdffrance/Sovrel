//go:build windows

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"sovrel.local/sovrel/internal/privatefile"
)

// secureAgentProfile is an explicit administrator migration. It leaves the
// scheduler disabled so the administrator can review the printed plan summary
// before enabling LocalSystem. It never removes backup data or an active task.
func secureAgentProfile(ctx context.Context, configPath string, out io.Writer) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("review and secure the Windows plans from an elevated terminal")
	}
	layout, err := installedSetupLayout()
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(configPath), filepath.Clean(layout.config)) {
		return errors.New("agent secure requires the installed Sovrel profile")
	}
	if _, err := runSchtasks(ctx, "/Query", "/TN", windowsAgentTask); err == nil {
		return errors.New("disable the agent after its current backup finishes, then run agent secure; this command never interrupts an active backup")
	}
	if err := secureWindowsEntry(layout.admin); err != nil {
		return err
	}
	plans, err := ListPlans(configPath)
	if err != nil {
		return err
	}
	if err := secureWindowsDirectoryChain(layout.admin, plansRoot(configPath)); err != nil {
		return err
	}
	seenCaches := make(map[string]bool)
	seenRepos := make(map[string]bool)
	for _, plan := range plans {
		if !windowsPathWithin(layout.admin, plan.Config) {
			return fmt.Errorf("backup plan outside the installed profile: %s", plan.Config)
		}
		if err := secureWindowsDirectoryChain(layout.admin, filepath.Dir(plan.Config)); err != nil {
			return err
		}
		if err := replaceWindowsPrivateFile(plan.Config); err != nil {
			return err
		}
		c, err := readConfig(plan.Config)
		if err != nil {
			return fmt.Errorf("review plan %s: %w", plan.Name, err)
		}
		for _, key := range []string{c.LocalVault, c.SecretFile, c.PublicKey} {
			if key == "" || !windowsPathWithin(layout.admin, key) {
				return fmt.Errorf("plan %s keeps its vault or key outside the installed profile", plan.Name)
			}
			if err := secureWindowsDirectoryChain(layout.admin, filepath.Dir(key)); err != nil {
				return err
			}
			if err := secureWindowsOptionalFile(key); err != nil {
				return err
			}
		}
		for _, job := range c.Jobs {
			if job.Database == nil || job.Database.DefaultsFile == "" {
				continue
			}
			credentials := job.Database.DefaultsFile
			if !windowsPathWithin(layout.admin, credentials) {
				return fmt.Errorf("plan %s keeps database credentials outside the installed profile", plan.Name)
			}
			if err := secureWindowsDirectoryChain(layout.admin, filepath.Dir(credentials)); err != nil {
				return err
			}
			if err := replaceWindowsPrivateFile(credentials); err != nil {
				return err
			}
		}
		if c.CacheDir == "" || !windowsPathWithin(layout.admin, c.CacheDir) || strings.EqualFold(c.CacheDir, layout.admin) {
			return fmt.Errorf("plan %s keeps its cache outside the installed profile", plan.Name)
		}
		if !seenCaches[strings.ToLower(filepath.Clean(c.CacheDir))] {
			if err := secureWindowsDirectoryChain(layout.admin, filepath.Dir(c.CacheDir)); err != nil {
				return err
			}
			if err := replaceUntrustedWindowsCache(c.CacheDir); err != nil {
				return err
			}
			seenCaches[strings.ToLower(filepath.Clean(c.CacheDir))] = true
		}
		if repo := c.Repository.LocalPath; repo != "" && windowsPathWithin(layout.admin, repo) {
			key := strings.ToLower(filepath.Clean(repo))
			if !seenRepos[key] {
				if _, err := os.Lstat(repo); err == nil {
					if err := secureWindowsDirectoryChain(layout.admin, filepath.Dir(repo)); err != nil {
						return err
					}
					if err := secureWindowsTree(repo); err != nil {
						return err
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					return err
				}
				seenRepos[key] = true
			}
		}
	}
	if _, err := os.Lstat(layout.kit); err == nil {
		if err := secureWindowsTree(layout.kit); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := checkWindowsAgentProfile(configPath, ""); err != nil {
		return err
	}
	for _, plan := range plans {
		if err := checkWindowsAgentProfile(configPath, plan.Config); err != nil {
			return err
		}
	}
	seals, err := windowsAgentPlanManifest(configPath)
	if err != nil {
		return err
	}
	if err := writeWindowsAgentRebootMarker(seals); err != nil {
		return err
	}
	sealByName := make(map[string]string, len(seals))
	for _, seal := range seals {
		sealByName[seal.Name] = seal.SHA256
	}
	for _, plan := range plans {
		c, err := readConfig(plan.Config)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Plan %s → %s\n", plan.Name, planDestination(c))
		fmt.Fprintf(out, "  Config SHA-256: %s\n", sealByName[plan.Name])
		fmt.Fprintf(out, "  Encryption: %s; compression: %s; retention: %d days\n", c.Encryption, c.Compression, c.RetentionDays)
		if c.Repository.Endpoint != "" {
			fmt.Fprintf(out, "  S3 endpoint: %s\n", redactedWindowsEndpoint(c.Repository.Endpoint))
		}
		if c.Replica != nil {
			replica := c
			replica.Repository = *c.Replica
			fmt.Fprintf(out, "  Replica: %s\n", planDestination(replica))
			if c.Replica.Endpoint != "" {
				fmt.Fprintf(out, "  Replica S3 endpoint: %s\n", redactedWindowsEndpoint(c.Replica.Endpoint))
			}
		}
		for _, job := range c.Jobs {
			for _, source := range job.Roots {
				fmt.Fprintf(out, "  Source: %s\n", source.Path)
			}
			if job.Database != nil {
				fmt.Fprintf(out, "  Database: %s\n", job.Database.Name)
			}
		}
	}
	fmt.Fprintln(out, "Review these sources and destinations. Restart Windows to close old user-held file handles, then run 'sovrel agent enable --user root' as administrator to resume automatic backups.")
	return nil
}

func redactedWindowsEndpoint(endpoint string) string {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "(invalid endpoint)"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func secureWindowsOptionalFile(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return replaceWindowsPrivateFile(path)
}

func replaceWindowsPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("refusing linked or non-regular private file: %s", path)
	}
	old, err := os.Open(path)
	if err != nil {
		return err
	}
	opened, err := old.Stat()
	if err != nil || !os.SameFile(info, opened) {
		old.Close()
		return fmt.Errorf("private file changed while opening: %s", path)
	}
	const limit = 16 << 20
	data, err := io.ReadAll(io.LimitReader(old, limit+1))
	closeErr := old.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if len(data) > limit {
		return fmt.Errorf("private file is too large to migrate safely: %s", path)
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".sovrel-private-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := privatefile.RestrictOpen(temp, 0600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	// An old handle can still write to the previous inode. Rename replaces it
	// only when Windows permits replacement; otherwise migration fails closed.
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("replace private file %s: %w", path, err)
	}
	return checkWindowsAgentPath(path, false, false)
}

func secureWindowsDirectoryChain(root, target string) error {
	if !windowsPathWithin(root, target) {
		return fmt.Errorf("profile path escapes %s: %s", root, target)
	}
	relative, err := filepath.Rel(root, target)
	if err != nil {
		return err
	}
	path := root
	for _, segment := range strings.Split(relative, string(filepath.Separator)) {
		if segment == "." {
			continue
		}
		path = filepath.Join(path, segment)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(path, 0700); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := secureWindowsEntry(path); err != nil {
			return err
		}
	}
	return nil
}

func secureWindowsEntry(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !info.IsDir() && !info.Mode().IsRegular() {
		return fmt.Errorf("refusing linked or special profile entry: %s", path)
	}
	mode := os.FileMode(0600)
	if info.IsDir() {
		mode = 0700
	}
	if err := privatefile.Restrict(path, mode); err != nil {
		return err
	}
	return checkWindowsAgentPath(path, info.IsDir(), false)
}

func secureWindowsTree(root string) error {
	if err := secureWindowsEntry(root); err != nil {
		return err
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := secureWindowsTree(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

const cacheArchiveStamp = "20060102-150405.000000000"

// The old cache is never used as trusted input. Protect only its directories
// so a later uninstall can verify the entire profile before removing it.
// Pin each ancestor while descending and never traverse a reparse point.
func protectArchivedCacheDir(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open archived cache directory %s: %w", path, err)
	}
	dir := os.NewFile(uintptr(h), path)
	defer dir.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("refusing linked or invalid archived cache directory: %s", path)
	}
	if err := privatefile.RestrictOpen(dir, 0700); err != nil {
		return err
	}
	children, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, child := range children {
		p := filepath.Join(path, child.Name())
		name, err := windows.UTF16PtrFromString(p)
		if err != nil {
			return err
		}
		attr, err := windows.GetFileAttributes(name)
		if err != nil {
			return err
		}
		if attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("refusing linked archived cache entry: %s", p)
		}
		if attr&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
			if err := protectArchivedCacheDir(p); err != nil {
				return err
			}
		}
	}
	return nil
}

func protectPreviousWindowsCaches(path string) error {
	parent := filepath.Dir(path)
	siblings, err := os.ReadDir(parent)
	if err != nil {
		return err
	}
	prefix := filepath.Base(path) + ".pre-system-agent-"
	for _, entry := range siblings {
		name := entry.Name()
		if len(name) != len(prefix)+len(cacheArchiveStamp) || !strings.EqualFold(name[:len(prefix)], prefix) {
			continue
		}
		stamp := name[len(prefix):]
		if parsed, err := time.Parse(cacheArchiveStamp, stamp); err != nil || parsed.Format(cacheArchiveStamp) != stamp {
			continue
		}
		if err := protectArchivedCacheDir(filepath.Join(parent, name)); err != nil {
			return err
		}
	}
	return nil
}

func replaceUntrustedWindowsCache(path string) error {
	if _, err := os.Lstat(path); err == nil {
		stamp := time.Now().UTC().Format(cacheArchiveStamp)
		saved := path + ".pre-system-agent-" + stamp
		if _, err := os.Lstat(saved); err == nil {
			return fmt.Errorf("cache archive already exists: %s", saved)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(path, saved); err != nil {
			return fmt.Errorf("preserve old agent cache: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := protectPreviousWindowsCaches(path); err != nil {
		return err
	}
	// The agent must never inherit a personal grant, even briefly during
	// migration. Set the owner and protected, inheritable ACL at creation.
	sd, err := windows.SecurityDescriptorFromString("O:BAD:P(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	if err := windows.CreateDirectory(name, sa); err != nil {
		return fmt.Errorf("create protected system cache: %w", err)
	}
	return checkWindowsAgentPath(path, true, false)
}
