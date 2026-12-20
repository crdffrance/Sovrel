package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/privatefile"
)

const dsmCLI = "/volume1/sovrel-admin/bin/sovrel"

func automaticTarget() (DesktopTargets, error) {
	if runtime.GOOS == "linux" {
		if self, err := os.Executable(); err == nil && self == dsmCLI {
			return DesktopTargets{CLI: dsmCLI}, nil
		}
	}
	return InstalledDesktopTargets()
}

// ReadAutomaticPolicy returns an empty policy for installations without a
// system updater. The policy lives beside the administrator-owned CLI.
func ReadAutomaticPolicy() (string, error) {
	targets, err := automaticTarget()
	if err != nil {
		return "", err
	}
	return readAutomaticPolicy(targets.CLI + ".update-policy")
}

// NewerVersion compares release versions using the updater's channel ordering.
func NewerVersion(candidate, current string) bool {
	newVersion, newErr := orderRelease(candidate)
	oldVersion, oldErr := orderInstalled(current)
	return newErr == nil && oldErr == nil && newVersion.newerThan(oldVersion)
}

func validAutomaticPolicy(policy string) bool {
	return policy == "stable" || policy == "preview" || policy == "off"
}

func readAutomaticPolicy(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 16 {
		return "", errors.New("invalid automatic update policy file")
	}
	file, err := openAutomaticPolicy(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !opened.Mode().IsRegular() || opened.Size() > 16 || !os.SameFile(info, opened) {
		return "", errors.New("automatic update policy changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 17))
	if len(data) > 16 {
		return "", errors.New("automatic update policy is too large")
	}
	if err != nil {
		return "", err
	}
	policy := strings.TrimSpace(string(data))
	if !validAutomaticPolicy(policy) {
		return "", errors.New("automatic update policy must be stable, preview or off")
	}
	return policy, nil
}

func elevatedAutomaticTarget() (DesktopTargets, error) {
	if err := requireDesktopElevation(); err != nil {
		return DesktopTargets{}, err
	}
	targets, err := automaticTarget()
	if err != nil {
		return DesktopTargets{}, err
	}
	self, err := os.Executable()
	if err != nil {
		return DesktopTargets{}, err
	}
	same := filepath.Clean(self) == targets.CLI
	if runtime.GOOS == "windows" {
		same = strings.EqualFold(filepath.Clean(self), targets.CLI)
	}
	if !same {
		return DesktopTargets{}, errors.New("use the installed Sovrel CLI for automatic updates")
	}
	if err := requireTrustedAutomaticCLI(targets.CLI); err != nil {
		return DesktopTargets{}, fmt.Errorf("untrusted installed CLI: %w", err)
	}
	return targets, regularFile(targets.CLI)
}

// SetAutomaticPolicy changes only the channel or enablement of a system
// updater. It never accepts a path, command, or release server.
func SetAutomaticPolicy(policy string) error {
	if !validAutomaticPolicy(policy) {
		return errors.New("automatic update policy must be stable, preview or off")
	}
	targets, err := elevatedAutomaticTarget()
	if err != nil {
		return err
	}
	path := targets.CLI + ".update-policy"
	if _, err := readAutomaticPolicy(path); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".sovrel-update-policy-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := fmt.Fprintln(file, policy); err != nil {
		_ = file.Close()
		return err
	}
	if err := privatefile.RestrictOpen(file, 0644); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// RunAutomatic checks the same signed release manifests as the manual updater.
func RunAutomatic(ctx context.Context, version string, out io.Writer) error {
	_, err := NewClient().runAutomatic(ctx, version, out, nil)
	return err
}

func (client *Client) runAutomatic(ctx context.Context, version string, out io.Writer, check func() error) (string, error) {
	targets, err := elevatedAutomaticTarget()
	if err != nil {
		return "", err
	}
	policy, err := readAutomaticPolicy(targets.CLI + ".update-policy")
	if err != nil || policy == "" || policy == "off" {
		return "", err
	}
	client.beforeInstall = policyCheck(targets.CLI+".update-policy", policy, check)
	candidate, err := client.CheckForPlatformChannel(ctx, version, runtime.GOOS, runtime.GOARCH, policy)
	if err != nil {
		return "", err
	}
	if candidate == nil {
		return "", CheckInstalledPair(ctx, version)
	}
	if targets.GUI == "" || (runtime.GOOS == "linux" && errors.Is(regularFile(targets.GUI), os.ErrNotExist)) {
		if err = client.Apply(ctx, candidate, targets.CLI); err != nil {
			return "", err
		}
		return candidate.Tag, nil
	}
	lock, err := lockUpdate(targets.CLI)
	if err != nil {
		return "", err
	}
	defer unlockUpdate(lock)
	// Honor a change made during the release check, before staging or swapping.
	if err = policyCheck(targets.CLI+".update-policy", policy, nil)(); err != nil {
		return "", err
	}
	applyErr := client.applyDesktopPair(ctx, candidate, targets, nil)
	if errors.Is(applyErr, filelock.ErrBusy) {
		// Deferred at preflight. Do not overwrite the previous installation
		// receipt with a failure when no replacement was attempted.
		return "", applyErr
	}
	status := DesktopUpdateStatus{State: "complete", Version: candidate.Tag, Time: time.Now().UTC()}
	status.Message = "Sovrel was updated to " + candidate.Tag + "."
	if applyErr != nil {
		status.State, status.Message = "failed", applyErr.Error()
	}
	fmt.Fprintln(out, status.Message)
	if err = errors.Join(applyErr, writeDesktopUpdateStatus(targets.CLI, status)); err != nil {
		return "", err
	}
	return candidate.Tag, nil
}
