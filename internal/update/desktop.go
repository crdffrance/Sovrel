package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type DesktopTargets struct {
	CLI        string
	GUI        string
	BundleInfo string
}

func InstalledDesktopTargets() (DesktopTargets, error) {
	switch runtime.GOOS {
	case "linux":
		return DesktopTargets{CLI: "/usr/local/bin/sovrel", GUI: "/usr/local/bin/sovrel-gui"}, nil
	case "darwin":
		return DesktopTargets{
			CLI:        "/Library/Application Support/Sovrel-System/bin/sovrel",
			GUI:        "/Library/Application Support/Sovrel-System/Sovrel.app/Contents/MacOS/Sovrel",
			BundleInfo: "/Library/Application Support/Sovrel-System/Sovrel.app/Contents/Info.plist",
		}, nil
	case "windows":
		programFiles, err := desktopProgramFiles()
		if err != nil {
			return DesktopTargets{}, err
		}
		base := filepath.Join(programFiles, "Sovrel")
		return DesktopTargets{CLI: filepath.Join(base, "sovrel.exe"), GUI: filepath.Join(base, "Sovrel-GUI.exe")}, nil
	default:
		return DesktopTargets{}, errors.New("desktop updates require Linux, Windows or macOS")
	}
}

// CI publishes development pairs as main-<commit>. Accept full Git object
// IDs only for the local health check. checkDesktopPair still requires an
// exact match, and neither update channel can select these unordered builds.
var desktopBuildID = regexp.MustCompile(`^main-[0-9a-f]{40}([0-9a-f]{24})?$`)

func desktopVersion(ctx context.Context, path string) (string, error) {
	command := exec.CommandContext(ctx, path, "--version")
	if runtime.GOOS == "linux" {
		command.Env = append(os.Environ(), "LC_ALL=C")
	}
	hideUpdateConsole(command)
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("check desktop executable: %w", err)
	}
	version := strings.TrimSpace(string(output))
	if _, _, err := parseInstalledVersion(version); err != nil && !desktopBuildID.MatchString(version) {
		return "", errors.New("desktop executable returned an invalid version")
	}
	return version, nil
}

func checkDesktopPair(ctx context.Context, targets DesktopTargets, version string) error {
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return err
	}
	cliVersion, err := executableVersion(ctx, targets.CLI)
	if err != nil {
		return fmt.Errorf("CLI version check failed: %w", err)
	}
	if cliVersion != version {
		return fmt.Errorf("CLI version mismatch: got %q, want %q", cliVersion, version)
	}
	guiVersion, err := desktopVersion(ctx, targets.GUI)
	if err != nil {
		var exit *exec.ExitError
		if runtime.GOOS == "linux" && errors.As(err, &exit) && missingDesktopLibrary(exit.ExitCode(), exit.Stderr) {
			// A headless Debian installation can keep the signed GUI and CLI
			// in sync even when the optional desktop libraries are absent.
			return checkLinuxDesktopBuild(targets.GUI)
		}
		return fmt.Errorf("desktop version check failed: %w", err)
	}
	if guiVersion != version {
		return fmt.Errorf("desktop version mismatch: got %q, want %q", guiVersion, version)
	}
	return nil
}

// CheckInstalledPair prevents an "up to date" result based solely on the
// CLI after an interrupted desktop update. Never execute a sibling selected
// by the caller or a test/development copy of the program.
func CheckInstalledPair(ctx context.Context, version string) error {
	t, e := InstalledDesktopTargets()
	if e != nil {
		return e
	}
	self, e := os.Executable()
	if e != nil {
		return e
	}
	if self != t.CLI && !(runtime.GOOS == "windows" && strings.EqualFold(self, t.CLI)) {
		return nil
	}
	if runtime.GOOS == "linux" && errors.Is(regularFile(t.GUI), os.ErrNotExist) {
		return nil
	}
	if e = checkInstalledPair(ctx, t, version); e != nil {
		return fmt.Errorf("desktop installation inconsistent, use the verified installer or update --rollback: %w", e)
	}
	return nil
}

func checkInstalledPair(ctx context.Context, t DesktopTargets, version string) error {
	if e := checkDesktopPair(ctx, t, version); e != nil {
		return e
	}
	if t.BundleInfo == "" {
		return nil
	}
	v, _, e := parseInstalledVersion(version)
	if e != nil {
		return e
	}
	want := fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
	for _, key := range []string{"CFBundleShortVersionString", "CFBundleVersion"} {
		b, e := exec.CommandContext(ctx, "/usr/bin/plutil", "-extract", key, "raw", "--", t.BundleInfo).Output()
		if e != nil {
			return fmt.Errorf("read %s: %w", key, e)
		}
		if strings.TrimSpace(string(b)) != want {
			return fmt.Errorf("%s does not match %s", key, want)
		}
	}
	return nil
}

func missingDesktopLibrary(exitCode int, stderr []byte) bool {
	return exitCode == 127 && strings.Contains(string(stderr), ": error while loading shared libraries:") &&
		strings.Contains(string(stderr), ": cannot open shared object file: No such file or directory")
}

func checkLinuxDesktopBuild(path string) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read desktop build information: %w", err)
	}
	if info.Path != "sovrel.local/sovrel/cmd/sovrel-gui" {
		return errors.New("expected a Sovrel desktop executable")
	}
	var goos, goarch string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS":
			goos = setting.Value
		case "GOARCH":
			goarch = setting.Value
		}
	}
	if goos != "linux" || goarch != runtime.GOARCH {
		return errors.New("desktop executable targets a different system or architecture")
	}
	return nil
}

func stageExecutable(target string, input io.Reader, size int64) (string, error) {
	if size <= 0 || size > maxBinary {
		return "", errors.New("invalid desktop executable size")
	}
	pattern := ".sovrel-desktop-update-"
	if runtime.GOOS == "windows" {
		pattern += "*.exe"
	}
	file, err := os.CreateTemp(filepath.Dir(target), pattern)
	if err != nil {
		return "", err
	}
	name := file.Name()
	remove := true
	defer func() {
		_ = file.Close()
		if remove {
			_ = os.Remove(name)
		}
	}()
	n, err := io.CopyN(file, input, size)
	if err != nil || n != size {
		return "", errors.New("truncated desktop executable")
	}
	if err := file.Chmod(0755); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	remove = false
	return name, nil
}

func extractDesktop(archive string, targets DesktopTargets) (staged DesktopTargets, err error) {
	defer func() {
		if err != nil {
			_ = os.Remove(staged.CLI)
			_ = os.Remove(staged.GUI)
		}
	}()
	write := func(name string, input io.Reader, size int64) error {
		var target *string
		switch name {
		case "sovrel.exe", "./sovrel":
			if staged.CLI != "" {
				return errors.New("duplicate CLI in desktop archive")
			}
			target = &staged.CLI
		case "sovrel-gui.exe", "./sovrel-gui":
			if staged.GUI != "" {
				return errors.New("duplicate GUI in desktop archive")
			}
			target = &staged.GUI
		default:
			return nil
		}
		path := targets.CLI
		if target == &staged.GUI {
			path = targets.GUI
		}
		var stageErr error
		*target, stageErr = stageExecutable(path, input, size)
		return stageErr
	}
	if strings.HasSuffix(archive, ".zip") {
		reader, openErr := zip.OpenReader(archive)
		if openErr != nil {
			return staged, openErr
		}
		defer reader.Close()
		for _, file := range reader.File {
			if file.Name != "sovrel.exe" && file.Name != "sovrel-gui.exe" {
				continue
			}
			if !file.Mode().IsRegular() || file.UncompressedSize64 > maxBinary {
				return staged, errors.New("invalid executable in desktop ZIP")
			}
			input, openErr := file.Open()
			if openErr != nil {
				return staged, openErr
			}
			writeErr := write(file.Name, input, int64(file.UncompressedSize64))
			closeErr := input.Close()
			if writeErr != nil {
				return staged, writeErr
			}
			if closeErr != nil {
				return staged, closeErr
			}
		}
	} else if strings.HasSuffix(archive, ".tar.gz") {
		file, openErr := os.Open(archive)
		if openErr != nil {
			return staged, openErr
		}
		defer file.Close()
		compressed, openErr := gzip.NewReader(file)
		if openErr != nil {
			return staged, openErr
		}
		defer compressed.Close()
		reader := tar.NewReader(compressed)
		linuxPackage := strings.TrimSuffix(filepath.Base(archive), ".tar.gz")
		for {
			header, nextErr := reader.Next()
			if errors.Is(nextErr, io.EOF) {
				break
			}
			if nextErr != nil {
				return staged, nextErr
			}
			name := header.Name
			if runtime.GOOS == "linux" {
				switch name {
				case linuxPackage + "/sovrel":
					name = "./sovrel"
				case linuxPackage + "/sovrel-gui":
					name = "./sovrel-gui"
				}
			}
			if name != "./sovrel" && name != "./sovrel-gui" {
				continue
			}
			if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
				return staged, errors.New("invalid executable in desktop TAR")
			}
			if err := write(name, reader, header.Size); err != nil {
				return staged, err
			}
		}
	} else {
		return staged, errors.New("unsupported desktop archive format")
	}
	if staged.CLI == "" || staged.GUI == "" {
		return staged, errors.New("desktop archive does not contain both executables")
	}
	return staged, nil
}

func restoreDesktopTargets(targets, backups DesktopTargets, indexes []int) error {
	targetsList := []string{targets.CLI, targets.GUI}
	backupList := []string{backups.CLI, backups.GUI}
	var problems []error
	for _, i := range indexes {
		link, err := pendingLink(backupList[i], ".sovrel-desktop-restore-")
		if err == nil {
			err = replaceDesktopExecutable(link, targetsList[i])
			_ = os.Remove(link)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("restore %s: %w", targetsList[i], err))
		}
	}
	return errors.Join(problems...)
}

func restoreBundle(ctx context.Context, t DesktopTargets, version string) error {
	if t.BundleInfo == "" {
		return nil
	}
	tmp, e := stageDesktopBundleInfo(ctx, t.BundleInfo, version)
	if e != nil {
		return e
	}
	defer os.Remove(tmp)
	if e = os.Rename(tmp, t.BundleInfo); e == nil {
		syncDirectory(filepath.Dir(t.BundleInfo))
	}
	return e
}
func recoverSealedPair(ctx context.Context, t, b DesktopTargets) error {
	if e := requireTrustedDesktopTargets(t); e != nil {
		return e
	}
	if e := requireTrustedDesktopTargets(b); e != nil {
		return e
	}
	if e := verifyRollbackSeal(t, b); e != nil {
		return e
	}
	version, e := executableVersion(ctx, b.CLI)
	if e != nil {
		return e
	}
	if e = checkDesktopPair(ctx, b, version); e != nil {
		return e
	}
	if e = restoreDesktopTargets(t, b, []int{1, 0}); e != nil {
		return e
	}
	if e = restoreBundle(ctx, t, version); e != nil {
		return e
	}
	return checkInstalledPair(ctx, t, version)
}
func replaceDesktopPair(ctx context.Context, targets, staged DesktopTargets, wantVersion string) error {
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return err
	}
	if err := requireTrustedDesktopTargets(staged); err != nil {
		return err
	}
	paths := []string{targets.CLI, targets.GUI}
	stages := []string{staged.CLI, staged.GUI}
	backups := DesktopTargets{CLI: targets.CLI + ".previous", GUI: targets.GUI + ".previous"}
	backupPaths := []string{backups.CLI, backups.GUI}
	for _, path := range paths {
		if err := regularFile(path); err != nil {
			return err
		}
	}
	// Do not rotate a mixed pair into the sealed rollback slots. A crash
	// before the CLI commit can leave only the GUI at the new version.
	if err := checkDesktopPair(ctx, staged, wantVersion); err != nil {
		return err
	}
	current, err := executableVersion(ctx, targets.CLI)
	if err != nil {
		return err
	}
	if err = checkDesktopPair(ctx, targets, current); err != nil {
		if e := recoverSealedPair(ctx, targets, backups); e != nil {
			return errors.Join(err, e)
		}
		current, err = executableVersion(ctx, targets.CLI)
		if err != nil {
			return err
		}
	}
	var bundleStage string
	if targets.BundleInfo != "" {
		var err error
		bundleStage, err = stageDesktopBundleInfo(ctx, targets.BundleInfo, wantVersion)
		if err != nil {
			return fmt.Errorf("prepare desktop bundle version: %w", err)
		}
		defer os.Remove(bundleStage)
	}
	for i, path := range paths {
		link, err := pendingLink(path, ".sovrel-desktop-previous-")
		if err != nil {
			return err
		}
		if err := replaceDesktopExecutable(link, backupPaths[i]); err != nil {
			_ = os.Remove(link)
			return err
		}
	}
	if err := writeRollbackSeal(targets, backups); err != nil {
		return fmt.Errorf("protect previous desktop version: %w", err)
	}
	// The CLI is the commit point used by the next version check.
	// Publish it last, after both the GUI and the Finder metadata are durable.
	if err := replaceDesktopExecutable(stages[1], paths[1]); err != nil {
		return fmt.Errorf("replace GUI: %w", err)
	}
	syncDirectory(filepath.Dir(targets.GUI))
	if bundleStage != "" {
		if err := os.Rename(bundleStage, targets.BundleInfo); err != nil {
			return errors.Join(err, restoreDesktopTargets(targets, backups, []int{1}))
		}
		syncDirectory(filepath.Dir(targets.BundleInfo))
	}
	if err := replaceDesktopExecutable(stages[0], paths[0]); err != nil {
		return errors.Join(fmt.Errorf("replace CLI: %w", err), restoreDesktopTargets(targets, backups, []int{1}), restoreBundle(ctx, targets, current))
	}
	if err := checkInstalledPair(ctx, targets, wantVersion); err != nil {
		return errors.Join(err, recoverSealedPair(context.WithoutCancel(ctx), targets, backups))
	}
	syncDirectory(filepath.Dir(targets.CLI))
	syncDirectory(filepath.Dir(targets.GUI))
	return nil
}

// ApplyDesktopPair verifies a signed release, stages both binaries beside their
// targets, and restores both previous binaries if the swap or health check fails.
func (c *Client) ApplyDesktopPair(ctx context.Context, candidate *Candidate, targets DesktopTargets) error {
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return err
	}
	lock, err := lockUpdate(targets.CLI)
	if err != nil {
		return err
	}
	defer unlockUpdate(lock)
	return c.applyDesktopPair(ctx, candidate, targets, nil)
}

func desktopArchiveTempDir(cli string) (string, error) {
	return os.MkdirTemp(filepath.Dir(cli), ".sovrel-desktop-update-")
}

// applyDesktopPair runs with the installation lock held. Before swapping the
// files, an interactive updater can let the running app close cleanly.
func (c *Client) applyDesktopPair(ctx context.Context, candidate *Candidate, targets DesktopTargets, beforeSwap func() error) error {
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return err
	}
	if candidate == nil || candidate.Arch != runtime.GOARCH {
		return errors.New("invalid desktop update candidate")
	}
	wantArchive, err := desktopArchive(candidate.Tag, runtime.GOOS, runtime.GOARCH)
	if err != nil || candidate.Archive != wantArchive {
		return errors.New("desktop update archive does not match this computer")
	}
	if err := VerifySignature(candidate.checksums, candidate.signature); err != nil {
		return err
	}
	if hash, err := checksumFor(candidate.checksums, candidate.Archive); err != nil || hash != candidate.SHA256 {
		return errors.New("desktop update candidate changed after verification")
	}
	if err := regularFile(targets.CLI); err != nil {
		return err
	}
	if err := regularFile(targets.GUI); err != nil {
		return err
	}
	current, err := executableVersion(ctx, targets.CLI)
	if err != nil {
		return err
	}
	oldVersion, err := orderInstalled(current)
	if err != nil {
		return err
	}
	newVersion, err := orderRelease(candidate.Tag)
	if err != nil || !newVersion.newerThan(oldVersion) {
		return errors.New("refusing a desktop update that is not newer")
	}
	// The archive is verified again while being extracted. Keep it in the
	// protected installation directory: an inherited TMPDIR may be writable
	// by the desktop account even when this updater runs as root.
	dir, err := desktopArchiveTempDir(targets.CLI)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	archive, err := c.download(ctx, candidate, dir)
	if err != nil {
		return err
	}
	staged, err := extractDesktop(archive, targets)
	if err != nil {
		return err
	}
	defer os.Remove(staged.CLI)
	defer os.Remove(staged.GUI)
	if err := requireTrustedDesktopTargets(staged); err != nil {
		return err
	}
	if err := checkDesktopPair(ctx, staged, candidate.Tag); err != nil {
		return fmt.Errorf("signed desktop archive failed its version checks: %w", err)
	}
	if beforeSwap != nil {
		if err := beforeSwap(); err != nil {
			return err
		}
	}
	replacement, err := c.guardSwap(ctx, staged.CLI)
	if err != nil {
		return err
	}
	if replacement != nil {
		defer replacement.Close()
	}
	return replaceDesktopPair(ctx, targets, staged, candidate.Tag)
}

// RollbackDesktopPair swaps both installed executables with their previous
// versions, preserving the current pair as the next rollback candidate.
func RollbackDesktopPair(ctx context.Context, targets DesktopTargets) (string, error) {
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return "", err
	}
	lock, err := lockUpdate(targets.CLI)
	if err != nil {
		return "", err
	}
	defer unlockUpdate(lock)
	return rollbackDesktopPair(ctx, targets, nil)
}

func rollbackDesktopPair(ctx context.Context, targets DesktopTargets, beforeSwap func() error) (string, error) {
	if err := requireTrustedDesktopTargets(targets); err != nil {
		return "", err
	}
	backups := DesktopTargets{CLI: targets.CLI + ".previous", GUI: targets.GUI + ".previous"}
	if err := requireTrustedDesktopTargets(backups); err != nil {
		return "", err
	}
	if err := verifyRollbackSeal(targets, backups); err != nil {
		return "", err
	}
	staged := DesktopTargets{}
	pattern := ".sovrel-desktop-rollback-"
	if runtime.GOOS == "windows" {
		pattern += "*.exe"
	}
	var err error
	staged.CLI, err = pendingLink(backups.CLI, pattern)
	if err != nil {
		return "", err
	}
	defer os.Remove(staged.CLI)
	staged.GUI, err = pendingLink(backups.GUI, pattern)
	if err != nil {
		return "", err
	}
	defer os.Remove(staged.GUI)
	if err := requireTrustedDesktopTargets(staged); err != nil {
		return "", err
	}
	version, err := executableVersion(ctx, staged.CLI)
	if err != nil {
		return "", err
	}
	if err := checkDesktopPair(ctx, staged, version); err != nil {
		return "", err
	}
	if beforeSwap != nil {
		if err := beforeSwap(); err != nil {
			return "", err
		}
	}
	current, e := executableVersion(ctx, targets.CLI)
	if e != nil || checkDesktopPair(ctx, targets, current) != nil {
		if e = recoverSealedPair(ctx, targets, backups); e != nil {
			return "", e
		}
		return version, nil
	}
	if err := replaceDesktopPair(ctx, targets, staged, version); err != nil {
		return "", err
	}
	return version, nil
}
