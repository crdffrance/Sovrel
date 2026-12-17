package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"slices"
	"strings"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver"
	"fyne.io/fyne/v2/widget"
	"golang.org/x/crypto/argon2"
)

// This is a local privacy screen. It does not change repository credentials
// or the privileges of other programs running under the same OS account.
const privacyKey = "desktop.lock.v1"

func passwordDigest(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
}
func privacyRecord(value string, native bool) string {
	var salt [16]byte
	rand.Read(salt[:])
	mode := byte(0)
	if native {
		mode = 1
	}
	data := append([]byte{mode}, salt[:]...)
	return base64.RawStdEncoding.EncodeToString(append(data, passwordDigest(value, salt[:])...))
}
func privacyData(record string) []byte {
	if len(record) != 66 {
		return nil
	}
	b, err := base64.RawStdEncoding.Strict().DecodeString(record)
	if err != nil || len(b) != 49 || b[0] > 1 {
		return nil
	}
	return b
}
func acceptsPassword(record, value string) bool {
	b := privacyData(record)
	return b != nil && subtle.ConstantTimeCompare(passwordDigest(value, b[1:17]), b[17:]) == 1
}

type privacyScreen struct {
	locked     bool
	generation uint64
	content    fyne.CanvasObject
	held       heldOverlays
	entry      *widget.Entry
	verify     func(fyne.Window, string) func() bool
}

// Keep asynchronous dialogs (including completion and error details) out
// of the unlock screen. Restore the live stack in order after authentication.
type heldOverlays []fyne.CanvasObject

func (s *heldOverlays) Add(o fyne.CanvasObject) {
	if o != nil {
		*s = append(*s, o)
	}
}
func (s *heldOverlays) List() []fyne.CanvasObject { return *s }
func (s *heldOverlays) Top() fyne.CanvasObject {
	if len(*s) == 0 {
		return nil
	}
	return (*s)[len(*s)-1]
}
func (s *heldOverlays) Remove(o fyne.CanvasObject) {
	if i := slices.Index(*s, o); i >= 0 {
		clear((*s)[i:])
		*s = (*s)[:i]
	}
}

type privateCanvas struct {
	fyne.Canvas
	screen *privacyScreen
}

func (c *privateCanvas) Overlays() fyne.OverlayStack {
	if c.screen.locked {
		return &c.screen.held
	}
	return c.Canvas.Overlays()
}
func (c *privateCanvas) Focus(o fyne.Focusable) {
	if !c.screen.locked {
		c.Canvas.Focus(o)
	}
}

type privateWindow struct {
	fyne.Window
	canvas *privateCanvas
}

func (w *privateWindow) Canvas() fyne.Canvas { return w.canvas }
func (w *privateWindow) RunNative(f func(any)) {
	if native, ok := w.Window.(driver.NativeWindow); ok {
		native.RunNative(f)
	}
}
func (u *desktopUI) refreshPrivacyTray() {
	if u.tray != nil && u.tray.ready && u.tray.refreshMenu != nil {
		u.tray.refreshMenu()
	}
}
func (u *desktopUI) lockDesktop() {
	prefs := u.app.Preferences()
	record := prefs.String(privacyKey)
	if record == "" {
		return
	}
	s := &u.privacy
	s.generation++
	generation := s.generation
	c := u.window.(*privateWindow).canvas.Canvas
	stack := c.Overlays()
	c.Unfocus()
	if !s.locked {
		s.content = u.window.Content()
		s.held = slices.Clone(stack.List())
		s.locked = true
	} else if s.entry != nil {
		s.entry.SetText("")
	}
	if len(stack.List()) > 0 {
		stack.Remove(stack.List()[0])
	}
	entry := password()
	s.entry = entry
	entry.SetPlaceHolder(tr("Password"))
	reason := tr("Unlock Sovrel")
	message := widget.NewLabel("")
	unlock := widget.NewButton(reason, nil)
	unlock.Importance = widget.HighImportance
	native := widget.NewButton(tr("Use device authentication"), nil)
	if b := privacyData(record); b == nil || b[0] == 0 || !nativeUnlockSupported {
		native.Hide()
	}
	checking := false
	start := func(device bool) {
		if checking || !s.locked || generation != s.generation {
			return
		}
		checking = true
		value := entry.Text
		entry.SetText("")
		entry.Disable()
		unlock.Disable()
		native.Disable()
		verify := func() bool { return acceptsPassword(record, value) }
		if device {
			fn := s.verify
			if fn == nil {
				fn = nativeUnlock
			}
			verify = fn(u.window, reason)
		}
		go func() {
			ok := verify != nil && verify()
			u.dispatch(func() {
				if generation != s.generation || !s.locked {
					return
				}
				if !ok || prefs.String(privacyKey) != record {
					checking = false
					entry.Enable()
					unlock.Enable()
					native.Enable()
					message.SetText(tr("Could not unlock Sovrel. Try again."))
					c.Focus(entry)
					return
				}
				s.locked = false
				c.Unfocus()
				u.window.SetContent(s.content)
				for _, o := range s.held {
					stack.Add(o)
				}
				s.held = nil
				s.content = nil
				s.entry = nil
				u.refreshPrivacyTray()
				if pending := u.pendingSource; pending != "" {
					u.pendingSource = ""
					u.fileRequest(pending)
				} else if u.pendingNewPlan {
					u.pendingNewPlan = false
					u.startNewPlan()
				}
			})
		}()
	}
	unlock.OnTapped = func() { start(false) }
	native.OnTapped = func() { start(true) }
	entry.OnSubmitted = func(string) { start(false) }
	form := container.NewVBox(title(productName), entry, unlock, native, message)
	u.window.SetContent(container.NewCenter(container.NewGridWrap(fyne.NewSize(max(320, form.MinSize().Width), form.MinSize().Height), form)))
	c.Focus(entry)
	u.refreshPrivacyTray()
}

func (u *desktopUI) privacyControls() fyne.CanvasObject {
	prefs := u.app.Preferences()
	edit := widget.NewButton("", nil)
	lock := widget.NewButton(tr("Lock now"), u.lockDesktop)
	update := func() {
		if prefs.String(privacyKey) == "" {
			edit.SetText(tr("Set app password"))
			lock.Hide()
		} else {
			edit.SetText(tr("Remove app password"))
			lock.Show()
		}
	}
	update()
	edit.OnTapped = func() {
		existing := prefs.String(privacyKey)
		input, repeat := password(), password()
		form := widget.NewForm(formItem(tr("Password"), input))
		device := widget.NewCheck(tr("Use device authentication"), nil)
		if !nativeUnlockSupported || existing != "" {
			device.Hide()
		}
		if existing == "" {
			form.AppendItem(formItem(tr("Confirm password"), repeat))
		}
		hint := readout()
		hint.SetText(tr("Locks the window on launch and when closed to the tray. Backups and CLI access continue."))
		body := container.NewVBox(hint, form, device)
		box := dialog.NewCustomWithoutButtons(edit.Text, body, u.window)
		submit := widget.NewButton(edit.Text, nil)
		submit.Importance = widget.HighImportance
		closed := false
		box.SetOnClosed(func() { closed = true; input.SetText(""); repeat.SetText("") })
		submit.OnTapped = func() {
			v, n := input.Text, device.Checked
			if existing == "" && (v != repeat.Text || utf8.RuneCountInString(strings.TrimSpace(v)) < 12) {
				hint.SetText(tr("Enter the same password twice, at least 12 characters."))
				return
			}
			input.SetText("")
			repeat.SetText("")
			submit.Disable()
			gen := u.privacy.generation
			go func() {
				next := ""
				valid := true
				if existing == "" {
					next = privacyRecord(v, n)
				} else {
					valid = acceptsPassword(existing, v)
				}
				u.dispatch(func() {
					if closed {
						return
					}
					if !valid || gen != u.privacy.generation || existing != prefs.String(privacyKey) {
						hint.SetText(tr("Could not unlock Sovrel. Try again."))
						submit.Enable()
						return
					}
					prefs.SetString(privacyKey, next)
					box.Hide()
					update()
				})
			}()
		}
		box.SetButtons([]fyne.CanvasObject{widget.NewButton(tr("Cancel"), box.Hide), submit})
		box.Resize(fyne.NewSize(490, 320))
		box.Show()
	}
	return container.NewHBox(edit, lock)
}
