package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/privatefile"
)

const maxBinary = 128 << 20

func lockUpdate(target string) (*os.File, error) {
	path := target + ".update.lock"
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("update lock is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := filelock.Lock(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("another update is running: %w", err)
	}
	return file, nil
}

func unlockUpdate(file *os.File) {
	_ = filelock.Unlock(file)
	_ = file.Close()
}

func InstalledTarget() (string, error) {
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		return "", errors.New("automatic updates require Linux or DSM on amd64 or arm64")
	}
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	if path != "/usr/local/bin/sovrel" && path != "/volume1/sovrel-admin/bin/sovrel" {
		return "", errors.New("automatic updates require an installed Sovrel executable")
	}
	return path, nil
}

func executableVersion(ctx context.Context, path string) (string, error) {
	command := exec.CommandContext(ctx, path, "version")
	hideUpdateConsole(command)
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("check installed executable: %w", err)
	}
	value := strings.TrimSpace(string(output))
	if !strings.HasPrefix(value, "sovrel ") || strings.Contains(value, "\n") {
		return "", errors.New("executable returned an invalid version")
	}
	return strings.TrimPrefix(value, "sovrel "), nil
}

func regularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file: %s", path)
	}
	return nil
}

func (c *Client) download(ctx context.Context, candidate *Candidate, dir string) (string, error) {
	if candidate == nil || VerifySignature(candidate.checksums, candidate.signature) != nil {
		return "", errors.New("unverified update candidate")
	}
	if digest, err := checksumFor(candidate.checksums, candidate.Archive); err != nil || digest != candidate.SHA256 {
		return "", errors.New("update candidate checksum changed")
	}
	path := filepath.Join(dir, candidate.Archive)
	err := c.get(ctx, candidate.assetURL(candidate.Archive), "", maxArchive, func(response *http.Response) error {
		return storeArchive(response, path, candidate.SHA256)
	})
	if err != nil {
		return "", err
	}
	return path, nil
}

func storeArchive(response *http.Response, path, digest string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	removeOnFailure := true
	defer func() {
		if removeOnFailure {
			_ = os.Remove(path)
		}
	}()
	hash := sha256.New()
	count, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, maxArchive+1))
	syncErr := file.Sync()
	closeErr := file.Close()
	if copyErr != nil {
		var writeErr *os.PathError
		if errors.As(copyErr, &writeErr) {
			return copyErr
		}
		return &readFailure{copyErr}
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	if response.ContentLength > 0 && count < response.ContentLength {
		return &readFailure{io.ErrUnexpectedEOF}
	}
	if count > maxArchive || hex.EncodeToString(hash.Sum(nil)) != digest {
		return fmt.Errorf("%w: downloaded archive failed its signed SHA-256 checksum", ErrVerification)
	}
	removeOnFailure = false
	return nil
}

// DownloadVerified saves a release archive only after checking its pinned
// signature and entire SHA-256 digest. It does not execute package contents.
func (c *Client) DownloadVerified(ctx context.Context, candidate *Candidate, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return c.download(ctx, candidate, dir)
}

// DownloadVerifiedMacInstaller downloads the official migration package using
// the same signed manifest and checksum as the desktop update archives.
func (c *Client) DownloadVerifiedMacInstaller(ctx context.Context, candidate *Candidate, dir string) (string, error) {
	if candidate == nil {
		return "", errors.New("missing update candidate")
	}
	if err := VerifySignature(candidate.checksums, candidate.signature); err != nil {
		return "", errors.New("unverified update candidate")
	}
	if _, err := orderRelease(candidate.Tag); err != nil {
		return "", err
	}
	name := "sovrel-" + candidate.Tag + "-setup-macos-universal.pkg"
	digest, err := checksumFor(candidate.checksums, name)
	if err != nil {
		return "", fmt.Errorf("signed release has no macOS installer: %w", err)
	}
	installer := *candidate
	installer.Archive, installer.SHA256 = name, digest
	return c.DownloadVerified(ctx, &installer, dir)
}

func extractBinary(archive, target, packageName string) (result string, err error) {
	file, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return "", err
	}
	defer compressed.Close()
	reader := tar.NewReader(compressed)
	var staged string
	defer func() {
		if err != nil && staged != "" {
			os.Remove(staged)
		}
	}()
	for {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return "", nextErr
		}
		if header.Name != packageName+"/sovrel" {
			continue
		}
		if staged != "" || header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > maxBinary {
			return "", errors.New("invalid executable in signed archive")
		}
		stage, createErr := os.CreateTemp(filepath.Dir(target), ".sovrel-update-")
		if createErr != nil {
			return "", createErr
		}
		staged = stage.Name()
		_, copyErr := io.CopyN(stage, reader, header.Size)
		if copyErr == nil {
			copyErr = stage.Sync()
		}
		if copyErr == nil {
			copyErr = stage.Chmod(0755)
		}
		if copyErr == nil {
			copyErr = stage.Sync()
		}
		closeErr := stage.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
	}
	if staged == "" {
		return "", errors.New("signed archive has no executable")
	}
	return staged, nil
}

func syncDirectory(path string) {
	dir, err := os.Open(path)
	if err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
}

func pendingLink(source, pattern string) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(source), pattern)
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}
	if err := os.Link(source, path); err != nil {
		return "", err
	}
	return path, nil
}

// A version probe can briefly leave a mapped executable on Windows.
// Keep both names intact and retry the atomic rename while the image closes.
func renameCLI(from, to string) error {
	for attempt := 0; ; attempt++ {
		err := os.Rename(from, to)
		if runtime.GOOS != "windows" || err == nil || attempt >= 8 || (!errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.Errno(32)) && !errors.Is(err, syscall.Errno(33))) {
			return err
		}
		time.Sleep(min(25*time.Millisecond<<attempt, 500*time.Millisecond))
	}
}

func replaceWithBackup(ctx context.Context, target, staged, wantVersion string) error {
	if err := regularFile(target); err != nil {
		return err
	}
	if err := checkRootUpdateExecutable(target); err != nil {
		return err
	}
	backup := target + ".previous"
	tempBackup, err := pendingLink(target, ".sovrel-previous-")
	if err != nil {
		return fmt.Errorf("create rollback copy: %w", err)
	}
	defer os.Remove(tempBackup)
	if err := renameCLI(tempBackup, backup); err != nil {
		return fmt.Errorf("save rollback copy: %w", err)
	}
	if err := renameCLI(staged, target); err != nil {
		return fmt.Errorf("replace executable: %w", err)
	}
	syncDirectory(filepath.Dir(target))
	version, err := executableVersion(ctx, target)
	if err != nil || version != wantVersion {
		restore, linkErr := pendingLink(backup, ".sovrel-restore-")
		if linkErr != nil {
			return fmt.Errorf("new executable failed; rollback failed: %w", linkErr)
		}
		defer os.Remove(restore)
		if renameErr := renameCLI(restore, target); renameErr != nil {
			return fmt.Errorf("new executable failed; rollback failed: %w", renameErr)
		}
		syncDirectory(filepath.Dir(target))
		return fmt.Errorf("new executable failed its version check and was rolled back: got %q, error %v", version, err)
	}
	return nil
}

// Apply rechecks the signed metadata, verifies the entire archive, tests the
// staged executable, and replaces the installed file atomically.
func (c *Client) Apply(ctx context.Context, candidate *Candidate, target string) error {
	if candidate == nil || candidate.Archive != "sovrel-"+candidate.Tag+"-linux-"+candidate.Arch+".tar.gz" {
		return errors.New("invalid update candidate")
	}
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(target)); err != nil {
		return err
	}
	if err := VerifySignature(candidate.checksums, candidate.signature); err != nil {
		return err
	}
	lock, err := lockUpdate(target)
	if err != nil {
		return err
	}
	defer unlockUpdate(lock)
	hash, err := checksumFor(candidate.checksums, candidate.Archive)
	if err != nil || hash != candidate.SHA256 {
		return errors.New("update candidate changed after verification")
	}
	if err := regularFile(target); err != nil {
		return err
	}
	if err := checkRootUpdateExecutable(target); err != nil {
		return err
	}
	current, err := executableVersion(ctx, target)
	if err != nil {
		return err
	}
	oldVersion, err := orderInstalled(current)
	if err != nil {
		return err
	}
	newVersion, err := orderRelease(candidate.Tag)
	if err != nil || !newVersion.newerThan(oldVersion) {
		return errors.New("refusing an update that is not newer than the installed version")
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".sovrel-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	archive, err := c.download(ctx, candidate, dir)
	if err != nil {
		return err
	}
	staged, err := extractBinary(archive, target, "sovrel-"+candidate.Tag+"-linux-"+candidate.Arch)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	stagedVersion, err := executableVersion(ctx, staged)
	if err != nil || stagedVersion != candidate.Tag {
		return errors.New("signed archive contains an executable with the wrong version")
	}
	replacement, err := c.guardSwap(ctx, staged)
	if err != nil {
		return err
	}
	if replacement != nil {
		defer replacement.Close()
	}
	return replaceWithBackup(ctx, target, staged, candidate.Tag)
}

// Rollback restores the single saved previous executable and keeps the current
// executable as the next rollback candidate.
func Rollback(ctx context.Context, target string) (string, error) {
	if err := privatefile.CheckRootPathForWrite(filepath.Dir(target)); err != nil {
		return "", err
	}
	lock, err := lockUpdate(target)
	if err != nil {
		return "", err
	}
	defer unlockUpdate(lock)
	backup := target + ".previous"
	if err := regularFile(target); err != nil {
		return "", err
	}
	if err := checkRootUpdateExecutable(target); err != nil {
		return "", err
	}
	if err := regularFile(backup); err != nil {
		return "", fmt.Errorf("no previous executable: %w", err)
	}
	if err := checkRootUpdateExecutable(backup); err != nil {
		return "", err
	}
	version, err := executableVersion(ctx, backup)
	if err != nil {
		return "", err
	}
	staged, err := pendingLink(backup, ".sovrel-rollback-")
	if err != nil {
		return "", err
	}
	defer os.Remove(staged)
	current, err := pendingLink(target, ".sovrel-current-")
	if err != nil {
		return "", err
	}
	defer os.Remove(current)
	if err := renameCLI(staged, target); err != nil {
		return "", err
	}
	if got, err := executableVersion(ctx, target); err != nil || got != version {
		if restoreErr := renameCLI(current, target); restoreErr != nil {
			return "", fmt.Errorf("rollback health check failed and restore failed: %w", restoreErr)
		}
		return "", fmt.Errorf("rollback health check failed: got %q, error %v", got, err)
	}
	if err := renameCLI(current, backup); err != nil {
		if restoreErr := renameCLI(current, target); restoreErr != nil {
			return "", fmt.Errorf("rollback swap failed and restore failed: %w", restoreErr)
		}
		return "", fmt.Errorf("rollback swap failed: %w", err)
	}
	syncDirectory(filepath.Dir(target))
	return version, nil
}
