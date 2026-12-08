package main

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
	sovrelapp "sovrel.local/sovrel/internal/app"
)

var percentLine = regexp.MustCompile(`(?i)(?:backup|restore|verify|verification|prune)[^\n]*?\b(\d{1,3})%`)

type desktopUI struct {
	app            fyne.App
	window         fyne.Window
	service        *Service
	tabs           *container.AppTabs
	status         *widget.Label
	progress       *widget.ProgressBar
	indeterminate  *widget.ProgressBarInfinite
	progressText   *widget.Label
	activity       *widget.Label
	busy           bool
	sources        *widget.Label
	databases      *widget.Label
	snapshots      *widget.Select
	snapshotIDs    map[string]string
	statusText     *widget.Label
	agentText      *widget.Label
	cancelButton   *widget.Button
	updateInfo     UpdateInfo
	updateText     *widget.Label
	updateInstall  *widget.Button
	updateRollback *widget.Button
}

func newDesktopUI(a fyne.App, window fyne.Window) *desktopUI {
	return &desktopUI{app: a, window: window, service: &Service{}, snapshotIDs: make(map[string]string)}
}

func field(value string) *widget.Entry { e := widget.NewEntry(); e.SetText(value); return e }
func password() *widget.Entry          { return widget.NewPasswordEntry() }
func readout() *widget.Label {
	label := widget.NewLabel("")
	label.Wrapping = fyne.TextWrapWord
	return label
}
func formItem(label string, object fyne.CanvasObject) *widget.FormItem {
	return widget.NewFormItem(label, object)
}
func section(title string, body fyne.CanvasObject) fyne.CanvasObject {
	return widget.NewCard(title, "", body)
}

func (u *desktopUI) content() fyne.CanvasObject {
	u.status = widget.NewLabel("Ready")
	u.progress = widget.NewProgressBar()
	u.progress.Hide()
	u.indeterminate = widget.NewProgressBarInfinite()
	u.indeterminate.Hide()
	u.progressText = widget.NewLabel("")
	u.activity = readout()
	u.statusText, u.agentText, u.sources, u.databases = readout(), readout(), readout(), readout()
	u.snapshots = widget.NewSelect(nil, nil)
	u.snapshots.PlaceHolder = "Select a restore point"
	u.updateText = widget.NewLabel("Check for a newer signed release.")
	u.updateText.Wrapping = fyne.TextWrapWord

	u.tabs = container.NewAppTabs(
		container.NewTabItem("Overview", u.overviewPage()),
		container.NewTabItem("Sources", u.sourcesPage()),
		container.NewTabItem("Restore", u.restorePage()),
		container.NewTabItem("Schedule", u.schedulePage()),
		container.NewTabItem("Maintenance", u.maintenancePage()),
		container.NewTabItem("Setup", u.setupPage()),
		container.NewTabItem("Activity", u.activityPage()),
	)
	u.tabs.SetTabLocation(container.TabLocationLeading)
	u.cancelButton = widget.NewButton("Cancel operation", func() {
		if result, err := u.service.CancelOperation(); err != nil {
			u.message("Cancellation", err)
		} else {
			u.log(result)
		}
	})
	u.cancelButton.Disable()
	footer := container.NewVBox(widget.NewSeparator(), container.NewBorder(nil, nil, u.status, u.cancelButton, u.progressText), u.progress, u.indeterminate)
	version := widget.NewLabel("Sovrel " + sovrelapp.Version + "  ·  www.crdf.fr")
	header := container.NewBorder(nil, nil, widget.NewLabelWithStyle("Sovrel", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), container.NewHBox(widget.NewButton("About", u.about), widget.NewButton("Refresh", u.refresh)), version)
	return container.NewBorder(header, footer, nil, nil, u.tabs)
}

func (u *desktopUI) activityPage() fyne.CanvasObject {
	return container.NewBorder(container.NewHBox(widget.NewLabelWithStyle("Recent activity", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), widget.NewButton("Clear", func() { u.activity.SetText("") })), nil, nil, nil, container.NewVScroll(u.activity))
}

func (u *desktopUI) overviewPage() fyne.CanvasObject {
	backup := widget.NewButton("Back up now", u.backupNow)
	backup.Importance = widget.HighImportance
	return container.NewVScroll(container.NewVBox(
		widget.NewLabelWithStyle("Protect what matters", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewLabel("Add a folder, choose a destination, and restore from dated snapshots."), backup,
		section("Repository status", u.statusText), section("Scheduled agent", u.agentText),
		widget.NewButton("View restore points", func() { u.tabs.SelectIndex(2) }),
	))
}

func (u *desktopUI) sourcesPage() fyne.CanvasObject {
	path := field("")
	path.SetPlaceHolder("/path/to/folder")
	choose := widget.NewButton("Choose folder…", func() { u.chooseFolder(func(selected string) { path.SetText(selected) }) })
	add := widget.NewButton("Add folder", func() {
		u.action("Add folder", func() (string, error) { return u.service.AddDirectory(strings.TrimSpace(path.Text)) })
	})
	remove := widget.NewButton("Remove folder", func() {
		selected := strings.TrimSpace(path.Text)
		dialog.ShowConfirm("Stop backing up this folder?", "Existing restore points remain available.", func(yes bool) {
			if yes {
				u.action("Remove folder", func() (string, error) { return u.service.RemoveDirectory(selected) })
			}
		}, u.window)
	})
	job, engine, database, host, user, secret := field(""), widget.NewSelect([]string{"mariadb", "mysql"}, nil), field(""), field("localhost"), field(""), password()
	engine.SetSelected("mariadb")
	addDatabase := widget.NewButton("Add database", func() {
		request := sovrelapp.DesktopDatabase{Job: job.Text, Engine: engine.Selected, Database: database.Text, Host: host.Text, Username: user.Text, Password: secret.Text}
		secret.SetText("")
		u.action("Add database", func() (string, error) {
			result, err := u.service.AddDatabase(request)
			request.Password = ""
			return result, err
		})
	})
	removeDatabase := widget.NewButton("Remove database", func() {
		name := strings.TrimSpace(job.Text)
		dialog.ShowConfirm("Stop backing up this database?", "Existing restore points remain available.", func(yes bool) {
			if yes {
				u.action("Remove database", func() (string, error) { return u.service.RemoveDatabase(name) })
			}
		}, u.window)
	})
	return container.NewVScroll(container.NewVBox(
		section("Folders", container.NewVBox(u.sources, container.NewGridWithColumns(2, path, choose), container.NewHBox(add, remove))),
		section("MariaDB / MySQL", container.NewVBox(u.databases, widget.NewForm(formItem("Backup name", job), formItem("Engine", engine), formItem("Database", database), formItem("Host", host), formItem("User", user), formItem("Password", secret)), container.NewHBox(addDatabase, removeDatabase))),
	))
}

func (u *desktopUI) restorePage() fyne.CanvasObject {
	selectedPath := field("")
	selectedPath.SetPlaceHolder("Optional path within the snapshot")
	destination := field("")
	destination.SetPlaceHolder("Choose a new, empty destination")
	choose := widget.NewButton("Choose destination…", func() { u.chooseFolder(func(path string) { destination.SetText(path) }) })
	restore := widget.NewButton("Restore selected snapshot", func() {
		id := u.snapshotIDs[u.snapshots.Selected]
		if id == "" {
			u.message("Restore", fmt.Errorf("select a restore point"))
			return
		}
		path := strings.TrimSpace(destination.Text)
		dialog.ShowConfirm("Restore this snapshot?", "Sovrel restores into a fresh destination and will not overwrite existing files.", func(yes bool) {
			if yes {
				u.action("Restore", func() (string, error) { return u.service.Restore(id, strings.TrimSpace(selectedPath.Text), path) })
			}
		}, u.window)
	})
	restore.Importance = widget.HighImportance
	return container.NewVScroll(container.NewVBox(section("Restore point", container.NewVBox(
		widget.NewLabel("Choose a dated snapshot."), u.snapshots,
		widget.NewForm(formItem("Path in snapshot", selectedPath), formItem("Destination", destination)), choose, restore,
	))))
}

func (u *desktopUI) schedulePage() fyne.CanvasObject {
	backup, verify, prune, clock := field("daily"), field("7d"), field("7d"), field("02:15")
	save := widget.NewButton("Save schedule", func() {
		u.action("Save schedule", func() (string, error) { return u.service.Schedule(backup.Text, verify.Text, prune.Text, clock.Text) })
	})
	return container.NewVScroll(container.NewVBox(
		section("Automatic backups", container.NewVBox(
			widget.NewLabel("The backup agent also checks integrity and applies retention on its own schedule."),
			widget.NewForm(formItem("Backup interval", backup), formItem("Backup time (HH:MM)", clock), formItem("Verify interval", verify), formItem("Prune interval", prune)),
			save, container.NewHBox(widget.NewButton("Enable agent", func() { u.action("Enable agent", u.service.AgentEnable) }), widget.NewButton("Disable agent", func() { u.action("Disable agent", u.service.AgentDisable) })),
		)),
	))
}

func (u *desktopUI) maintenancePage() fyne.CanvasObject {
	u.updateInstall = widget.NewButton("Install update", func() {
		dialog.ShowConfirm("Install update?", "Sovrel will close and ask for administrator approval.", func(yes bool) {
			if yes {
				u.action("Install update", func() (string, error) { return u.service.InstallUpdate(false) })
			}
		}, u.window)
	})
	u.updateRollback = widget.NewButton("Restore previous version", func() {
		dialog.ShowConfirm("Restore previous version?", "Sovrel will close and ask for administrator approval.", func(yes bool) {
			if yes {
				u.action("Restore previous version", func() (string, error) { return u.service.InstallUpdate(true) })
			}
		}, u.window)
	})
	u.updateInstall.Disable()
	u.updateRollback.Disable()
	startup := widget.NewCheck("Open Sovrel when I sign in", func(enabled bool) {
		u.action("Startup setting", func() (string, error) { return u.service.SetStartup(enabled) })
	})
	if enabled, err := u.service.StartupStatus(); err == nil {
		startup.SetChecked(enabled)
	}
	return container.NewVScroll(container.NewVBox(
		section("Repository integrity", container.NewVBox(widget.NewLabel("Read and authenticate repository data."), widget.NewButton("Full verification", func() { u.action("Full verification", func() (string, error) { return u.service.Verify(true) }) }))),
		section("Retention", container.NewHBox(widget.NewButton("Preview", func() { u.action("Retention preview", func() (string, error) { return u.service.Prune(false) }) }), widget.NewButton("Apply retention", func() {
			dialog.ShowConfirm("Delete expired snapshots?", "This permanently removes snapshots outside retention.", func(yes bool) {
				if yes {
					u.action("Retention cleanup", func() (string, error) { return u.service.Prune(true) })
				}
			}, u.window)
		}))),
		section("Replica", widget.NewButton("Sync replica", func() { u.action("Replica sync", u.service.ReplicaSync) })),
		section("Updates", container.NewVBox(u.updateText, container.NewHBox(widget.NewButton("Check for updates", u.checkUpdate), u.updateInstall, u.updateRollback))),
		section("Desktop integration", container.NewVBox(startup, widget.NewButton("Test notification", func() { u.action("Test notification", u.service.EnableNotifications) }))),
	))
}

func (u *desktopUI) setupPage() fyne.CanvasObject {
	host, _ := os.Hostname()
	if host == "" {
		host = "backup-host"
	}
	hostField, source := field(host), field("")
	backendOptions := []string{"s3", "local"}
	if runtime.GOOS != "linux" {
		backendOptions = []string{"s3", "smb", "local"}
	}
	typeField := widget.NewSelect(backendOptions, nil)
	typeField.SetSelected("s3")
	bucket, region, endpoint, access, accessSecret := field(""), field("eu-central-1"), field(""), field(""), password()
	localPath, share, user, smbPassword, domain := field(""), field(""), field(""), password(), field("")
	encryption := widget.NewSelect([]string{"aes-256-gcm", "xchacha20-poly1305", "none"}, nil)
	encryption.SetSelected("aes-256-gcm")
	phrase, confirm := password(), password()
	retention := field("30")
	recover := widget.NewCheck("Reconnect an existing repository", nil)
	kit, prefix := field(""), field("")
	selectSource := widget.NewButton("Choose source folder…", func() { u.chooseFolder(func(path string) { source.SetText(path) }) })
	selectLocal := widget.NewButton("Choose local repository…", func() { u.chooseFolder(func(path string) { localPath.SetText(path) }) })
	selectKit := widget.NewButton("Choose recovery kit…", func() { u.chooseFolder(func(path string) { kit.SetText(path) }) })
	shares := widget.NewSelect(nil, func(value string) { share.SetText(value) })
	discover := widget.NewButton("Find connected SMB shares", func() {
		values, err := u.service.DiscoverShares()
		if err != nil {
			u.message("SMB discovery", err)
			return
		}
		if len(values) == 0 {
			u.message("SMB discovery", fmt.Errorf("no connected shares found; enter a share address manually"))
			return
		}
		shares.Options = values
		shares.Refresh()
		shares.SetSelected(values[0])
	})
	s3Form := widget.NewForm(formItem("Bucket", bucket), formItem("Region", region), formItem("Endpoint", endpoint), formItem("Access key ID", access), formItem("Secret access key", accessSecret))
	smbForm := widget.NewForm(formItem("Share", share), formItem("Connected shares", shares), formItem("User", user), formItem("Password", smbPassword), formItem("Domain", domain))
	localForm := container.NewVBox(widget.NewForm(formItem("Repository directory", localPath)), selectLocal)
	backend := container.NewStack(s3Form, smbForm, localForm)
	showBackend := func(value string) {
		s3Form.Hide()
		smbForm.Hide()
		localForm.Hide()
		switch value {
		case "s3":
			s3Form.Show()
		case "smb":
			smbForm.Show()
		case "local":
			localForm.Show()
		}
		discover.Hidden = value != "smb"
		discover.Refresh()
		backend.Refresh()
	}
	typeField.OnChanged = showBackend
	showBackend(typeField.Selected)
	submit := widget.NewButton("Initialize repository", func() {
		if phrase.Text != confirm.Text || len(phrase.Text) < 24 {
			u.message("Setup", fmt.Errorf("enter the same secret phrase twice, at least 24 characters"))
			return
		}
		days, err := strconv.Atoi(retention.Text)
		if err != nil {
			u.message("Setup", fmt.Errorf("retention must be a number of days"))
			return
		}
		request := sovrelapp.DesktopSetup{Host: hostField.Text, Source: source.Text, RepositoryType: typeField.Selected, Bucket: bucket.Text, Region: region.Text, Endpoint: endpoint.Text, AccessKeyID: access.Text, SecretAccessKey: accessSecret.Text, LocalPath: localPath.Text, SMBShare: share.Text, SMBUser: user.Text, SMBPassword: smbPassword.Text, SMBDomain: domain.Text, Encryption: encryption.Selected, Phrase: phrase.Text, BackupInterval: "daily", BackupTime: "02:15", VerifyInterval: "7d", PruneInterval: "7d", RetentionDays: days, Recover: recover.Checked, RecoveryKit: kit.Text, Prefix: prefix.Text}
		phrase.SetText("")
		confirm.SetText("")
		accessSecret.SetText("")
		smbPassword.SetText("")
		u.action("Repository setup", func() (string, error) {
			result, err := u.service.Setup(request)
			request.Phrase, request.SecretAccessKey, request.SMBPassword = "", "", ""
			return result, err
		})
	})
	submit.Importance = widget.HighImportance
	return container.NewVScroll(container.NewVBox(
		widget.NewLabel("Configure a new repository or reconnect an existing one. Keep the offline recovery kit away from this computer."),
		widget.NewForm(formItem("Computer name", hostField), formItem("Source folder", source)), selectSource,
		widget.NewForm(formItem("Storage destination", typeField)), backend, discover,
		widget.NewForm(formItem("Encryption", encryption), formItem("Secret phrase", phrase), formItem("Confirm phrase", confirm), formItem("Retention days", retention)),
		recover, widget.NewForm(formItem("Existing repository prefix", prefix), formItem("Recovery kit", kit)), selectKit, submit,
	))
}

func (u *desktopUI) chooseFolder(selected func(string)) {
	dialog.ShowFolderOpen(func(uri fyne.ListableURI, err error) {
		if err != nil {
			u.message("Choose folder", err)
		} else if uri != nil {
			selected(uri.Path())
		}
	}, u.window)
}

func (u *desktopUI) log(line string) {
	if line == "" {
		return
	}
	old := u.activity.Text
	if len(old) > 32<<10 {
		old = old[:32<<10]
	}
	u.activity.SetText(time.Now().Format("15:04:05") + "  " + line + "\n" + old)
}
func (u *desktopUI) message(title string, err error) {
	if err != nil {
		u.log(title + ": " + err.Error())
		dialog.ShowError(err, u.window)
	}
}
func (u *desktopUI) onOperationLine(line string) {
	fyne.Do(func() {
		u.log(line)
		u.progressText.SetText(line)
		if found := percentLine.FindStringSubmatch(line); len(found) == 2 {
			if value, err := strconv.Atoi(found[1]); err == nil {
				u.indeterminate.Stop()
				u.indeterminate.Hide()
				u.progress.Show()
				u.progress.SetValue(float64(value) / 100)
			}
		}
	})
}
func (u *desktopUI) action(label string, operation func() (string, error)) {
	if u.busy {
		return
	}
	u.busy = true
	u.status.SetText(label + "…")
	switch label {
	case "Backup", "Restore", "Full verification", "Retention preview", "Retention cleanup", "Replica sync":
		u.cancelButton.Enable()
	default:
		u.cancelButton.Disable()
	}
	u.progress.SetValue(0)
	u.progress.Hide()
	u.indeterminate.Show()
	u.indeterminate.Start()
	go func() {
		result, err := operation()
		fyne.Do(func() {
			u.busy = false
			u.cancelButton.Disable()
			u.progress.Hide()
			u.indeterminate.Stop()
			u.indeterminate.Hide()
			if err != nil {
				u.status.SetText(label + " failed")
				u.message(label, err)
			} else {
				u.status.SetText(label + " complete")
				u.log(label + ": " + result)
			}
			u.refresh()
		})
	}()
}
func (u *desktopUI) backupNow() { u.action("Backup", u.service.BackupNow) }
func (u *desktopUI) refresh() {
	go func() {
		data := u.service.Overview()
		fyne.Do(func() {
			if data.NeedsSetup {
				u.tabs.SelectIndex(5)
				u.status.SetText("Complete setup to start backing up")
				return
			}
			u.statusText.SetText(data.Status)
			u.agentText.SetText(data.Agent)
			u.sources.SetText(data.Sources)
			u.databases.SetText(data.Databases)
			options := []string{}
			u.snapshotIDs = make(map[string]string)
			for _, line := range strings.Split(data.Snapshots, "\n") {
				parts := strings.Split(line, "\t")
				if len(parts) < 4 {
					continue
				}
				timestamp := parts[1]
				if parsed, err := time.Parse(time.RFC3339, timestamp); err == nil {
					timestamp = parsed.Local().Format("2 Jan 2006, 15:04")
				}
				label := parts[3] + " · " + timestamp + " · " + parts[2] + " · " + parts[0][:min(12, len(parts[0]))]
				options = append(options, label)
				u.snapshotIDs[label] = parts[0]
			}
			u.snapshots.Options = options
			u.snapshots.Refresh()
			if len(options) > 0 && u.snapshots.Selected == "" {
				u.snapshots.SetSelected(options[0])
			}
			if data.Error != "" {
				u.status.SetText(data.Error)
			}
		})
	}()
}
func (u *desktopUI) checkUpdate() {
	go func() {
		info, err := u.service.CheckUpdate()
		fyne.Do(func() {
			if err != nil {
				u.message("Update check", err)
				return
			}
			u.updateInfo = info
			if info.Error != "" {
				u.updateText.SetText(info.Error)
			} else if info.Available {
				u.updateText.SetText("Sovrel " + info.Tag + " is available.")
			} else {
				u.updateText.SetText("Sovrel " + info.Current + " is up to date.")
			}
			if info.Available {
				u.updateInstall.Enable()
			} else {
				u.updateInstall.Disable()
			}
			if info.Previous {
				u.updateRollback.Enable()
			} else {
				u.updateRollback.Disable()
			}
		})
	}()
}
func (u *desktopUI) about() {
	website, _ := url.Parse("https://www.crdf.fr/")
	releases, _ := url.Parse("https://github.com/crdffrance/Sovrel/releases")
	dialog.NewCustom("About Sovrel", "Close", container.NewVBox(
		widget.NewLabelWithStyle("Sovrel", fyne.TextAlignCenter, fyne.TextStyle{Bold: true}),
		widget.NewLabelWithStyle("Version "+sovrelapp.Version, fyne.TextAlignCenter, fyne.TextStyle{}),
		widget.NewLabel("Incremental, verifiable backups for your computers and servers."),
		widget.NewHyperlink("www.crdf.fr", website),
		widget.NewHyperlink("Releases and source code", releases),
		widget.NewLabel("Apache-2.0"),
	), u.window).Show()
}
