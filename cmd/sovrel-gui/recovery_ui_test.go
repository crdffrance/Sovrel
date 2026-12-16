package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/vault"
)

func testExistingBackupRecovery(t *testing.T, u *desktopUI, config, restored string, testErrors bool, first, archivePath string) {
	t.Helper()
	before, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var saved app.Config
	if err := yaml.Unmarshal(before, &saved); err != nil {
		t.Fatal(err)
	}
	kit, err := app.DesktopRecoveryKit("default")
	if err != nil {
		t.Fatal(err)
	}
	location := app.DesktopSetup{RepositoryType: "local", LocalPath: saved.Repository.LocalPath, Prefix: saved.Repository.Prefix}
	if server := saved.Repository.SMB; server != nil {
		location.RepositoryType = "smb"
		location.SMBShare, location.SMBUser = server.Address(), server.Username
		location.SMBDomain, location.SMBPassword = server.Domain, server.Password
	} else if saved.Repository.Bucket != "" {
		location.RepositoryType = "s3"
		location.Bucket, location.Region, location.Endpoint = saved.Repository.Bucket, saved.Repository.Region, saved.Repository.Endpoint
		location.AccessKeyID, location.SecretAccessKey = saved.Repository.AccessKeyID, saved.Repository.SecretAccessKey
	}
	var w *recoveryWizard
	u.dispatch(func() {
		test.Tap(u.restore.openRecovery)
		w = u.recoveryWizard
		w.prefill(location)
	})
	waitForError := func(step int, text string) {
		t.Helper()
		waitDesktop(t, u, func() bool { return w.cancel == nil })
		u.dispatch(func() {
			if u.recoveryWizard != w || w.step != step || !strings.Contains(w.message.Text, text) {
				t.Errorf("unexpected recovery check on step %d: %s", w.step, w.message.Text)
			}
		})
		if t.Failed() {
			t.FailNow()
		}
	}
	if testErrors {
		empty := t.TempDir()
		u.dispatch(func() {
			w.form.local.SetText(empty)
			w.form.prefix.SetText("")
			test.Tap(w.form.test)
		})
		waitForError(0, "No "+productName+" backup was found here")
		if entries, err := os.ReadDir(empty); err != nil || len(entries) != 0 {
			t.Fatalf("test backup location wrote to an empty directory: %v", err)
		}
		u.dispatch(func() { w.prefill(location) })
	}
	if location.RepositoryType == "local" {
		// The folder selected at creation should also work on its own after
		// the original profile and the generated prefix have been lost.
		u.dispatch(func() { w.form.prefix.SetText("") })
	}
	u.dispatch(func() { test.Tap(w.form.test) })
	waitForError(0, productName+" backup found")
	if location.RepositoryType == "local" {
		u.dispatch(func() {
			if w.form.prefix.Text != location.Prefix || !w.checked {
				t.Errorf("wrong discovered folder: %q", w.form.prefix.Text)
			}
		})
	}
	u.dispatch(func() {
		if w.useKit.Checked != (saved.SecretMode != "phrase") {
			t.Errorf("wizard chose the wrong default recovery method for mode %q", saved.SecretMode)
		}
		if w.useKit.Disabled() != (saved.SecretMode != "phrase") {
			t.Errorf("wizard offered an unavailable phrase method for mode %q", saved.SecretMode)
		}
	})
	if testErrors {
		// With two possible repositories, continuing must stop at a choice.
		other := filepath.Join(location.LocalPath, "sovrel", "other-computer", "repo")
		if err := os.MkdirAll(other, 0700); err != nil {
			t.Fatal(err)
		}
		header, err := os.ReadFile(filepath.Join(location.LocalPath, location.Prefix, "repo", "recovery-v1"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "recovery-v1"), header, 0600); err != nil {
			t.Fatal(err)
		}
		u.dispatch(func() { w.form.prefix.SetText(""); test.Tap(w.next) })
		waitForError(0, "Several backups found")
		u.dispatch(func() {
			if w.locations.Hidden || len(w.locations.Options) != 2 || w.checked {
				t.Error("ambiguous backup advanced without a choice")
			}
			w.locations.SetSelected(location.Prefix)
			if !w.locations.Hidden || w.form.prefix.Text != location.Prefix || w.checked {
				t.Error("selected prefix did not invalidate the previous check")
			}
			test.Tap(w.form.test)
		})
		waitForError(0, productName+" backup found")
		// A changed path invalidates the previously successful source test.
		u.dispatch(func() {
			w.form.prefix.SetText("missing-prefix")
			test.Tap(w.next)
		})
		waitForError(0, "No "+productName+" backup was found here")
		u.dispatch(func() { w.prefill(location) })
	}
	u.dispatch(func() { test.Tap(w.next) })
	waitDesktop(t, u, func() bool { return w.cancel == nil && w.step == 1 })
	u.dispatch(func() { w.useKit.SetChecked(true) })
	if testErrors {
		incomplete := t.TempDir()
		u.dispatch(func() {
			w.kit.SetText(incomplete)
			test.Tap(w.next)
		})
		waitForError(1, "Could not read fingerprint.txt")
		wrongKey := filepath.Join(incomplete, "private.json")
		if err := vault.Keygen(wrongKey, filepath.Join(incomplete, "public.json")); err != nil {
			t.Fatal(err)
		}
		fingerprint, err := vault.ReadRecoveryFingerprint(filepath.Join(kit, "fingerprint.txt"))
		if err != nil {
			t.Fatal(err)
		}
		u.dispatch(func() {
			w.separate.SetChecked(true)
			w.key.SetText(wrongKey)
			w.fingerprint.SetText(strings.ToUpper(fingerprint))
			test.Tap(w.next)
		})
		waitForError(1, "does not match this backup")
		u.dispatch(func() { w.key.SetText(filepath.Join(kit, "private.json")) })
	} else {
		u.dispatch(func() { w.kit.SetText(kit) })
	}
	u.dispatch(func() { test.Tap(w.next) })
	waitDesktop(t, u, func() bool { return u.recoveryWizard == nil || w.cancel == nil })
	u.dispatch(func() {
		if u.recoveryWizard != nil || u.restore.recovery == nil || len(u.restore.filtered) != 2 || u.restore.fileFilter.Text != "" {
			t.Errorf("backup did not open with both restore points: %s", w.message.Text)
			return
		}
		u.restore.dateFilter.SetText(first)
	})
	if t.Failed() {
		t.FailNow()
	}
	waitDesktop(t, u, func() bool { return u.restore.entriesReady && u.restore.selected.ID == first })
	u.dispatch(func() {
		u.restore.tree.Select(archivePath)
		u.restore.destination.SetText(restored)
		test.Tap(u.restore.restore)
		confirm := journeyDialogButton(u.window.Canvas(), "Restore")
		if confirm == nil {
			t.Error("restore confirmation is missing")
			return
		}
		test.Tap(confirm)
	})
	if t.Failed() {
		t.FailNow()
	}
	waitDesktop(t, u, func() bool { return !u.busy && !u.restore.openResult.Hidden })
	if data, err := os.ReadFile(filepath.Join(restored, filepath.FromSlash(archivePath))); err != nil || string(data) != "first version" {
		t.Fatalf("file recovered from the original restore point: %q, %v", data, err)
	}
	if after, err := os.ReadFile(config); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("offline recovery changed the configured plan: %v", err)
	}
	u.dispatch(func() {
		test.Tap(u.restore.endRecovery)
		if u.restore.recovery != nil || u.restore.history.Recovery != nil {
			t.Error("closing recovery retained the offline connection")
		}
	})
	waitDesktop(t, u, func() bool { return !u.restore.loading && u.restore.stopEntries == nil })
	if saved.SecretMode == "phrase" {
		keyring := testKeyring{}
		var expectedID string
		secret, err := os.ReadFile(saved.SecretFile)
		if err != nil {
			t.Fatal(err)
		}
		u.dispatch(func() {
			test.Tap(u.restore.openRecovery)
			w = u.recoveryWizard
			w.prefill(location)
			test.Tap(w.next)
		})
		waitDesktop(t, u, func() bool { return w.cancel == nil && w.step == 1 })
		u.dispatch(func() {
			if w.useKit.Checked {
				t.Error("phrase recovery did not open by default")
			}
			expectedID = w.recoveryID
			if expectedID == "" {
				t.Error("missing verified repository ID")
			}
			w.credentials = keyring
			w.remember.SetChecked(true)
			w.phrase.SetText(strings.TrimSpace(string(secret)))
			test.Tap(w.next)
		})
		waitDesktop(t, u, func() bool { return u.recoveryWizard == nil || w.cancel == nil })
		u.dispatch(func() {
			if u.recoveryWizard != nil || u.restore.recovery == nil || u.restore.recovery.Phrase != "" || u.restore.history.UnlockedVault == nil {
				t.Errorf("phrase recovery did not create a sanitized session: %s", w.message.Text)
			} else if u.restore.history.UnlockedVault.RecoveryID() != expectedID {
				t.Error("recovered repository does not match the keyring lookup")
			}
			if w.phrase.Text != "" || w.form.smbPassword.Text != "" || w.form.secret.Text != "" {
				t.Error("wizard retained a credential")
			}
			test.Tap(u.restore.endRecovery)
			if u.restore.history.UnlockedVault != nil {
				t.Error("closing recovery retained the unlocked repository")
			}
		})
		waitDesktop(t, u, func() bool { return !u.restore.loading && u.restore.stopEntries == nil })
		// Closing SMB and S3 sessions clears credentials and invalidates the form ID.
		if len(keyring) != 1 || keyring[expectedID] != strings.TrimSpace(string(secret)) {
			t.Fatal("missing saved phrase")
		}
		u.dispatch(func() {
			test.Tap(u.restore.openRecovery)
			w = u.recoveryWizard
			w.credentials = keyring
			w.prefill(location)
			test.Tap(w.next)
		})
		waitDesktop(t, u, func() bool { return w.cancel == nil && w.step == 1 })
		u.dispatch(func() {
			if w.phrase.Text != "" || w.remember.Checked {
				t.Error("implicit keyring use")
			}
			test.Tap(w.useSaved)
		})
		waitDesktop(t, u, func() bool { return u.recoveryWizard == nil || w.cancel == nil })
		u.dispatch(func() {
			if u.restore.recovery == nil || u.restore.recovery.Phrase != "" || u.restore.history.UnlockedVault == nil {
				t.Errorf("keyring recovery failed: %s", w.message.Text)
				return
			}
			test.Tap(u.restore.endRecovery)
		})
	}
}
