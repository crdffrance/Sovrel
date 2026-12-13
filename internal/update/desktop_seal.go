package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type desktopRollbackSeal struct {
	Version int    `json:"version"`
	CLI     string `json:"cli_sha256"`
	GUI     string `json:"gui_sha256"`
}

func rollbackSealPath(targets DesktopTargets) string { return targets.CLI + ".previous-seal.json" }

func executableDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBinary {
		return "", errors.New("invalid rollback executable size")
	}
	hash := sha256.New()
	n, err := io.CopyN(hash, file, info.Size())
	if err != nil || n != info.Size() {
		return "", errors.New("rollback executable changed while hashing")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func writeRollbackSeal(targets, backups DesktopTargets) error {
	if err := requireTrustedDesktopTargets(backups); err != nil {
		return err
	}
	cliHash, err := executableDigest(backups.CLI)
	if err != nil {
		return err
	}
	guiHash, err := executableDigest(backups.GUI)
	if err != nil {
		return err
	}
	data, err := json.Marshal(desktopRollbackSeal{Version: 1, CLI: cliHash, GUI: guiHash})
	if err != nil {
		return err
	}
	sealPath := rollbackSealPath(targets)
	file, err := os.CreateTemp(filepath.Dir(sealPath), ".sovrel-rollback-seal-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := protectRollbackSeal(file); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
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
	if err := os.Rename(file.Name(), sealPath); err != nil {
		return err
	}
	syncDirectory(filepath.Dir(sealPath))
	return nil
}

func verifyRollbackSeal(targets, backups DesktopTargets) error {
	sealPath := rollbackSealPath(targets)
	info, err := os.Lstat(sealPath)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("rollback is unavailable for an update without a verified previous-version seal")
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 512 {
		return errors.New("invalid previous-version seal")
	}
	if err := requireTrustedRollbackSeal(sealPath); err != nil {
		return fmt.Errorf("untrusted previous-version seal: %w", err)
	}
	file, err := os.Open(sealPath)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if !opened.Mode().IsRegular() || opened.Size() > 512 || !os.SameFile(info, opened) {
		return errors.New("previous-version seal changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 513))
	if err != nil || len(data) > 512 {
		return errors.New("invalid previous-version seal")
	}
	var seal desktopRollbackSeal
	if err := json.Unmarshal(data, &seal); err != nil || seal.Version != 1 || len(seal.CLI) != 64 || len(seal.GUI) != 64 {
		return errors.New("invalid previous-version seal")
	}
	cliHash, err := executableDigest(backups.CLI)
	if err != nil {
		return err
	}
	guiHash, err := executableDigest(backups.GUI)
	if err != nil {
		return err
	}
	if cliHash != seal.CLI || guiHash != seal.GUI {
		return errors.New("previous-version executables do not match their verified seal")
	}
	return nil
}
