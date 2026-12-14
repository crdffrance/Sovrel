package main

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
)

type restoreViewState struct {
	ui                       *desktopUI
	recovery                 *app.DesktopSetup
	history                  app.DesktopHistory
	loaded, loading          bool
	requestID, entryID       uint64
	stopHistory, stopEntries context.CancelFunc
	snapshots, filtered      []model.Snapshot
	ambiguousSnapshots       map[string]bool
	selected                 model.Snapshot
	entries                  []app.RestoreEntry
	children                 map[string][]string
	folders                  map[string]bool
	selectedPath             string
	selectedPaths            map[string]bool
	entriesReady             bool

	footer, historyIndicator                                                                            *fyne.Container
	historyWait                                                                                         *widget.ProgressBarInfinite
	heading, message, contents, selection                                                               *widget.Label
	timeline                                                                                            *widget.List
	tree                                                                                                *widget.Tree
	dateFilter, fileFilter, destination                                                                 *widget.Entry
	restore, addSelection, clearSelection, openRecovery, endRecovery, editRecovery, refresh, openResult *widget.Button
	omittedFiles                                                                                        *widget.Button
}

func (u *desktopUI) restorePage() fyne.CanvasObject {
	r := &restoreViewState{ui: u}
	u.restore = r
	r.heading, r.message, r.contents, r.selection = headline(tr("Restore files")), readout(), caption(""), caption("")
	r.message.Hide()
	r.selection.SetText(tr("Whole restore point"))
	r.dateFilter, r.fileFilter, r.destination = field(""), field(""), field("")
	r.dateFilter.SetPlaceHolder(tr("Filter by date, folder or computer"))
	r.fileFilter.SetPlaceHolder(tr("Find a file or folder in this backup"))
	r.destination.SetPlaceHolder(tr("Choose a new, empty folder"))
	r.timeline = widget.NewList(func() int { return len(r.filtered) }, func() fyne.CanvasObject {
		return newSummaryRow()
	}, func(index int, object fyne.CanvasObject) {
		point := r.filtered[index]
		date, details, _ := strings.Cut(r.snapshotText(point), " · ")
		if point.OmittedEntries() != 0 {
			date += " · Partial"
		}
		object.(*summaryRow).set(date, details)
	})
	r.timeline.OnSelected = func(index int) {
		if index >= 0 && index < len(r.filtered) {
			r.selectSnapshot(r.filtered[index])
		}
	}
	r.tree = widget.NewTree(func(id widget.TreeNodeID) []widget.TreeNodeID { return r.children[id] },
		func(id widget.TreeNodeID) bool { return id == "" || r.folders[id] },
		func(folder bool) fyne.CanvasObject {
			icon := theme.DocumentIcon()
			if folder {
				icon = theme.FolderIcon()
			}
			name := widget.NewLabel("")
			name.Truncation = fyne.TextTruncateEllipsis
			return container.NewBorder(nil, nil, widget.NewIcon(icon), nil, name)
		},
		func(id widget.TreeNodeID, _ bool, object fyne.CanvasObject) {
			object.(*fyne.Container).Objects[0].(*widget.Label).SetText(path.Base(id))
		},
	)
	r.tree.OnSelected = func(id widget.TreeNodeID) {
		r.selectedPath = id
		r.showSelection()
		r.updateButtons()
	}
	r.dateFilter.OnChanged = func(string) { r.filterSnapshots() }
	r.fileFilter.OnChanged = func(string) { r.renderTree() }
	r.destination.OnChanged = func(string) { r.updateButtons() }
	r.restore = widget.NewButtonWithIcon(tr("Restore files"), theme.DownloadIcon(), r.confirmRestore)
	r.restore.Importance = widget.HighImportance
	r.openResult = widget.NewButton(tr("Open restored folder"), nil)
	r.openResult.Hide()
	r.clearSelection = widget.NewButton(tr("Select whole backup"), func() {
		r.tree.UnselectAll()
		r.selectedPath = ""
		r.selectedPaths = nil
		r.showSelection()
		r.updateButtons()
	})
	r.addSelection = widget.NewButton(tr("Add to restore"), func() {
		if r.selectedPath == "" {
			return
		}
		if r.selectedPaths == nil {
			r.selectedPaths = make(map[string]bool)
		}
		r.selectedPaths[r.selectedPath] = true
		r.showSelection()
		r.updateButtons()
	})
	choose := widget.NewButtonWithIcon(tr("Choose…"), theme.FolderOpenIcon(), func() {
		u.chooseFolder(func(parent string) {
			r.destination.SetText(restoreFolderSuggestion(parent, r.selected.Created))
		})
	})
	r.refresh = widget.NewButtonWithIcon(tr("Refresh"), theme.ViewRefreshIcon(), func() { r.loadHistory() })
	searchDates := widget.NewButtonWithIcon(tr("Find across dates"), theme.SearchIcon(), r.searchAcrossDates)
	r.openRecovery = widget.NewButtonWithIcon(tr("Open backup…"), theme.FolderOpenIcon(), u.startOfflineRecovery)
	r.endRecovery = widget.NewButton(tr("Close recovery"), func() { r.resetPlan(); r.ensureHistory() })
	r.editRecovery = widget.NewButton(tr("Edit connection"), u.startOfflineRecovery)
	r.omittedFiles = widget.NewButton(tr("Omitted files…"), r.showOmittedFiles)
	r.endRecovery.Hide()
	r.editRecovery.Hide()
	heading := container.NewBorder(nil, nil, nil, container.NewCenter(container.NewHBox(searchDates, r.refresh, r.openRecovery, r.editRecovery, r.endRecovery)), r.heading)
	r.historyWait = widget.NewProgressBarInfinite()
	r.historyWait.Hide()
	r.historyIndicator = container.NewVBox(caption(tr("Loading restore points…")), progressTrack(r.historyWait))
	r.historyIndicator.Hide()
	points := container.NewBorder(container.NewVBox(iconTitle(theme.HistoryIcon(), "Restore points"), r.dateFilter, r.historyIndicator), nil, nil, nil, r.timeline)
	fileHeading := container.NewBorder(nil, nil, title(tr("Files in this backup")), r.omittedFiles)
	files := container.NewBorder(container.NewVBox(fileHeading, r.fileFilter, accentLabel(r.contents, mutedTextColor)),
		container.NewBorder(nil, nil, nil, container.NewHBox(r.addSelection, r.clearSelection), r.selection), nil, nil, r.tree)
	panels := container.NewHSplit(card(points), card(files))
	panels.SetOffset(0.36)
	r.footer = container.NewVBox(card(container.NewVBox(
		widget.NewForm(formItem(tr("Restore to"), container.NewBorder(nil, nil, nil, choose, r.destination))),
		container.NewHBox(r.restore, r.openResult),
	)))
	r.updateButtons()
	return container.NewPadded(container.NewBorder(container.NewVBox(heading, r.message), r.footer, nil, nil, panels))
}

func (r *restoreViewState) searchAcrossDates() {
	if !r.loaded || r.loading {
		r.setMessage(tr("Load restore points before searching files."))
		return
	}
	query := field("")
	query.SetPlaceHolder(tr("File name or path"))
	status := readout()
	status.SetText(tr("Searches files in every restore point. This may take a while for a large repository."))
	wait := widget.NewProgressBarInfinite()
	wait.Hide()
	results := []app.RestoreSearchResult{}
	list := widget.NewList(func() int { return len(results) }, func() fyne.CanvasObject {
		return newSummaryRow()
	}, func(index int, object fyne.CanvasObject) {
		item := results[index]
		object.(*summaryRow).set(item.Path, dateTime(item.Snapshot.Created)+" · "+r.sourceLabel(item.Snapshot.Job)+" · "+displayBytes(item.Size))
	})
	var box dialog.Dialog
	var stopSearch context.CancelFunc
	list.OnSelected = func(index int) {
		if index < 0 || index >= len(results) {
			return
		}
		item := results[index]
		box.Hide()
		r.dateFilter.SetText("")
		r.fileFilter.SetText(item.Path)
		for i, point := range r.filtered {
			if point.ID == item.Snapshot.ID {
				r.timeline.Select(i)
				return
			}
		}
	}
	search := widget.NewButton(tr("Search"), nil)
	search.OnTapped = func() {
		if strings.TrimSpace(query.Text) == "" {
			status.SetText(tr("Enter a file name to search."))
			return
		}
		search.Disable()
		wait.Show()
		status.SetText(tr("Searching restore points…"))
		history, needle := r.history, query.Text
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		stopSearch = cancel
		go func() {
			defer cancel()
			found, err := history.SearchRestoreFiles(ctx, needle, 250)
			r.ui.dispatch(func() {
				wait.Hide()
				search.Enable()
				if err != nil {
					status.SetText(r.errorText(err))
					return
				}
				results = found
				list.Refresh()
				status.SetText(tr("%d matching file versions (up to 250 shown).", len(found)))
			})
		}()
	}
	query.OnSubmitted = func(string) { search.OnTapped() }
	box = dialog.NewCustom(tr("Find a file across dates"), tr("Done"), container.NewBorder(container.NewVBox(query, search, status, wait), nil, nil, nil, list), r.ui.window)
	box.SetOnClosed(func() {
		if stopSearch != nil {
			stopSearch()
		}
	})
	box.Resize(fyne.NewSize(min(r.ui.window.Canvas().Size().Width-44, 800), min(r.ui.window.Canvas().Size().Height-50, 580)))
	box.Show()
}

func (r *restoreViewState) setMessage(message string) {
	r.message.SetText(message)
	if message == "" {
		r.message.Hide()
	} else {
		r.message.Show()
	}
}

func (r *restoreViewState) setHistoryLoading(loading bool) {
	r.loading = loading
	if loading {
		r.historyWait.Show()
		r.historyIndicator.Show()
		r.refresh.Disable()
	} else {
		r.historyWait.Hide()
		r.historyIndicator.Hide()
		r.refresh.Enable()
	}
	r.updateButtons()
	r.ui.shell.Refresh()
}

func (r *restoreViewState) cancelReads() {
	if r.stopHistory != nil {
		r.stopHistory()
		r.stopHistory = nil
		r.requestID++
		r.setHistoryLoading(false)
	}
	if r.stopEntries != nil {
		r.stopEntries()
		r.stopEntries = nil
		r.entryID++
	}
}

func (r *restoreViewState) resetPlan() {
	r.cancelReads()
	if r.recovery != nil {
		r.recovery.SecretAccessKey, r.recovery.SMBPassword = "", ""
	}
	r.recovery = nil
	r.history = app.DesktopHistory{}
	r.openRecovery.Show()
	r.endRecovery.Hide()
	r.editRecovery.Hide()
	r.heading.SetText(tr("Restore files"))
	r.clearHistory()
	r.dateFilter.SetText("")
	r.fileFilter.SetText("")
}

func (r *restoreViewState) openBackup(request app.DesktopSetup, session app.DesktopHistory, points []model.Snapshot) {
	r.resetPlan()
	request.Phrase = ""
	r.recovery = &request
	r.history = session
	r.heading.SetText(tr("Restore from an existing backup"))
	r.openRecovery.Hide()
	r.endRecovery.Show()
	r.editRecovery.Show()
	r.showSnapshots(points)
	r.ui.tabs.SelectIndex(restoreView)
}

func (r *restoreViewState) clearHistory() {
	r.loaded = false
	r.snapshots, r.filtered = nil, nil
	r.ambiguousSnapshots = nil
	r.timeline.UnselectAll()
	r.timeline.Refresh()
	r.clearEntries()
	r.selected = model.Snapshot{}
	r.openResult.Hide()
	r.destination.SetText("")
	r.updateButtons()
}

func (r *restoreViewState) clearEntries() {
	r.entries, r.children, r.folders = nil, nil, nil
	r.entriesReady = false
	r.selectedPath = ""
	r.selectedPaths = nil
	r.tree.UnselectAll()
	r.tree.CloseAllBranches()
	r.tree.Refresh()
	r.contents.SetText("")
	r.selection.SetText(tr("Whole restore point"))
	r.updateButtons()
}

func (r *restoreViewState) showSelection() {
	if len(r.selectedPaths) == 0 {
		if r.selectedPath == "" {
			r.selection.SetText(tr("Whole restore point"))
		} else {
			r.selection.SetText(r.selectedPath)
		}
		return
	}
	var count, size int64
	for _, entry := range r.entries {
		if entry.Kind != "file" {
			continue
		}
		for selected := range r.selectedPaths {
			if entry.Path == selected || strings.HasPrefix(entry.Path, selected+"/") {
				count++
				size += entry.Size
				break
			}
		}
	}
	r.selection.SetText(tr("%d selected files · %s", count, displayBytes(size)))
}

func (r *restoreViewState) ensureHistory() {
	if r.loading {
		return
	}
	if !r.loaded {
		r.loadHistory()
	} else if r.selected.ID != "" && !r.entriesReady && r.stopEntries == nil {
		r.loadEntries()
	}
}

func (r *restoreViewState) loadHistory() {
	if r.loading || r.ui.busy {
		return
	}
	data := r.ui.overview
	if r.recovery == nil && (data.NeedsSetup || data.Config == "") {
		r.setMessage("Create a plan or choose Restore from an existing backup in Plans.")
		return
	}
	r.cancelReads()
	unlocked := r.history.UnlockedVault
	r.history = app.DesktopHistory{ConfigPath: data.Config}
	if r.recovery != nil {
		// A copy gives the asynchronous reader its own credentials while the
		// UI remains free to close the recovery session.
		copy := *r.recovery
		r.history.Recovery = &copy
		r.history.UnlockedVault = unlocked
	}
	history := r.history
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	r.stopHistory = cancel
	r.requestID++
	requestID := r.requestID
	r.setMessage("")
	r.setHistoryLoading(true)
	go func() {
		defer cancel()
		points, err := history.Snapshots(ctx)
		r.ui.dispatch(func() {
			if requestID != r.requestID {
				return
			}
			r.stopHistory = nil
			r.setHistoryLoading(false)
			if err != nil {
				r.loaded = false
				r.clearEntries()
				r.setMessage("Could not load restore points. Check the destination or recovery kit, then refresh.\n" + r.errorText(err))
				return
			}
			if len(points) != 0 && r.recovery == nil && points[0].Created.After(r.ui.latest[data.Config].Created) {
				r.ui.latest[data.Config] = points[0]
			}
			r.showSnapshots(points)
		})
	}()
}

func (r *restoreViewState) showSnapshots(points []model.Snapshot) {
	r.loaded = true
	r.setSnapshots(points)
	message := ""
	if len(points) == 0 {
		message = tr("No restore points are available yet.")
	} else if r.recovery != nil {
		message = countLabel(int64(len(points)), "restore point") + " · Read-only access"
	}
	r.setMessage(message)
	r.filterSnapshots()
	if r.selected.ID != "" && !r.entriesReady && r.stopEntries == nil {
		r.loadEntries()
	}
}

func (r *restoreViewState) setSnapshots(points []model.Snapshot) {
	r.snapshots = points
	r.ambiguousSnapshots = make(map[string]bool)
	first := make(map[string]string, len(points))
	for _, point := range points {
		label := r.snapshotLabel(point)
		if previous, found := first[label]; found {
			r.ambiguousSnapshots[previous] = true
			r.ambiguousSnapshots[point.ID] = true
		} else {
			first[label] = point.ID
		}
	}
}

func (r *restoreViewState) snapshotLabel(snapshot model.Snapshot) string {
	label := snapshot.Created.Local().Format("2 Jan 2006, 15:04:05") + " · " + r.sourceLabel(snapshot.Job) + " · " + snapshot.Host
	if snapshot.SkippedSourceEntries > 0 {
		label += " · " + tr("Partial (%s omitted)", countLabel(snapshot.OmittedEntries(), "source entry"))
	} else if snapshot.SkippedLockedFiles > 0 {
		label += " · " + tr("Partial (%s omitted)", countLabel(snapshot.SkippedLockedFiles, "locked item"))
	}
	return label
}

func (r *restoreViewState) snapshotText(snapshot model.Snapshot) string {
	label := r.snapshotLabel(snapshot)
	if r.ambiguousSnapshots[snapshot.ID] {
		label += " · " + snapshot.ID[:min(8, len(snapshot.ID))]
	}
	return label
}

func (r *restoreViewState) sourceLabel(job string) string {
	if r.recovery != nil {
		return snapshotJobLabel(job, nil)
	}
	return snapshotJobLabel(job, r.ui.overview.Sources)
}

func (r *restoreViewState) filterSnapshots() {
	query := strings.ToLower(strings.TrimSpace(r.dateFilter.Text))
	r.filtered = nil
	selectedIndex := -1
	for _, point := range r.snapshots {
		text := strings.ToLower(r.snapshotText(point) + " " + point.Created.Local().Format("2006-01-02") + " " + point.ID)
		if query != "" && !strings.Contains(text, query) {
			continue
		}
		if r.selected.ID == point.ID {
			selectedIndex = len(r.filtered)
		}
		r.filtered = append(r.filtered, point)
	}
	r.timeline.UnselectAll()
	r.timeline.Refresh()
	if len(r.filtered) == 0 {
		r.selected = model.Snapshot{}
		r.clearEntries()
		if r.stopEntries != nil {
			r.stopEntries()
			r.stopEntries = nil
			r.entryID++
		}
		if len(r.snapshots) != 0 {
			r.contents.SetText(tr("No restore points match this filter."))
		}
		return
	}
	if selectedIndex < 0 {
		selectedIndex = 0
	}
	r.timeline.Select(selectedIndex)
}

func (r *restoreViewState) selectSnapshot(point model.Snapshot) {
	if r.selected.ID != point.ID {
		r.selected = point
		r.clearEntries()
		r.loadEntries()
	}
}

func (r *restoreViewState) loadEntries() {
	if r.stopEntries != nil {
		r.stopEntries()
	}
	id := r.selected.ID
	if id == "" {
		return
	}
	r.entryID++
	entryID := r.entryID
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	r.stopEntries = cancel
	r.contents.SetText(tr("Reading the restore point…"))
	history := r.history
	go func() {
		defer cancel()
		entries, err := history.Entries(ctx, id)
		r.ui.dispatch(func() {
			if entryID != r.entryID {
				return
			}
			r.stopEntries = nil
			if err != nil {
				r.contents.SetText(tr("Could not read the backup. Refresh to try again.\n%s", r.errorText(err)))
				return
			}
			r.entries, r.entriesReady = entries, true
			r.renderTree()
		})
	}()
}

func (r *restoreViewState) renderTree() {
	if !r.entriesReady {
		return
	}
	children, folders := restoreTree(r.entries, r.fileFilter.Text)
	r.children, r.folders = children, folders
	r.tree.Refresh()
	if len(children[""]) == 0 && r.fileFilter.Text != "" {
		r.contents.SetText(tr("No matching files or folders."))
	} else {
		r.contents.SetText("")
	}
	r.updateButtons()
}

func restoreTree(entries []app.RestoreEntry, filter string) (map[string][]string, map[string]bool) {
	needle := strings.ToLower(strings.TrimSpace(filter))
	children := make(map[string][]string)
	folders := make(map[string]bool)
	seen := make(map[string]bool)
	for _, entry := range entries {
		if needle != "" && !strings.Contains(strings.ToLower(entry.Path), needle) {
			continue
		}
		if entry.Kind == "dir" {
			folders[entry.Path] = true
		}
		for item := entry.Path; item != "" && item != "." && !seen[item]; {
			seen[item] = true
			parent := path.Dir(item)
			if parent == "." || parent == item {
				parent = ""
			}
			children[parent] = append(children[parent], item)
			if parent != "" {
				folders[parent] = true
			}
			item = parent
		}
	}
	for _, list := range children {
		slices.Sort(list)
	}
	return children, folders
}

func (r *restoreViewState) updateButtons() {
	if r.selected.OmittedEntries() > 0 {
		r.omittedFiles.Show()
	} else {
		r.omittedFiles.Hide()
	}
	for _, connection := range []*widget.Button{r.openRecovery, r.editRecovery, r.endRecovery} {
		if r.ui.busy {
			connection.Disable()
		} else {
			connection.Enable()
		}
	}
	if r.ui.busy || r.loading || !r.entriesReady || r.selected.ID == "" || !filepath.IsAbs(r.destination.Text) {
		r.restore.Disable()
	} else {
		r.restore.Enable()
	}
	if r.selectedPath == "" && len(r.selectedPaths) == 0 {
		r.clearSelection.Disable()
	} else {
		r.clearSelection.Enable()
	}
	if r.selectedPath == "" || r.ui.busy {
		r.addSelection.Disable()
	} else {
		r.addSelection.Enable()
	}
}

func (r *restoreViewState) showOmittedFiles() {
	point := r.selected
	paths := readout()
	omitted := append(append([]string(nil), point.SkippedLockedPaths...), point.SkippedSourcePaths...)
	paths.SetText(strings.Join(omitted, "\n"))
	summary := readout()
	label := countLabel(point.OmittedEntries(), "source entry") + " omitted when this point was saved."
	if int64(len(omitted)) < point.OmittedEntries() {
		label += " " + tr("The backup log lists all paths.")
	}
	summary.SetText(label)
	box := dialog.NewCustom(tr("Omitted files"), tr("Done"), container.NewBorder(summary, nil, nil, nil, container.NewVScroll(paths)), r.ui.window)
	size := r.ui.window.Canvas().Size()
	box.Resize(fyne.NewSize(min(size.Width-44, 560), min(size.Height-50, 360)))
	box.Show()
}

func (r *restoreViewState) errorText(err error) string {
	if r.recovery != nil {
		return destinationError(*r.recovery, err)
	}
	return app.DesktopErrorMessage(r.history.ConfigPath, err)
}

func restoreFolderSuggestion(parent string, created time.Time) string {
	if maint.HasRestoreMarker(parent) {
		return parent
	}
	suggestion := filepath.Join(parent, "Sovrel restore "+created.Local().Format("2006-01-02_15-04-05"))
	if _, err := os.Lstat(suggestion); err == nil && !maint.HasRestoreMarker(suggestion) {
		suggestion += " " + time.Now().Format("15-04-05")
	}
	return suggestion
}

func confirmEmptyFolder(destination string) error {
	if !filepath.IsAbs(destination) {
		return errors.New(tr("choose an absolute restore folder"))
	}
	info, err := os.Lstat(destination)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New(tr("choose a new or empty folder for restored files"))
	}
	if maint.HasRestoreMarker(destination) {
		return nil
	}
	dir, err := os.Open(destination)
	if err != nil {
		return err
	}
	defer dir.Close()
	if _, err := dir.Readdirnames(1); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New(tr("the destination already contains files. Choose a new or empty folder"))
	}
	return nil
}

func restoreSafetyMessage(point model.Snapshot, resuming bool) string {
	message := tr("Warning: restored files will be readable in the destination. Choose a private folder.")
	if resuming {
		message += "\n" + tr("Sovrel will check the files from the interrupted restore and continue in this folder.")
	} else {
		message += "\n" + tr("Sovrel writes to a new or empty folder and will not overwrite existing files.")
	}
	if omitted := point.OmittedEntries(); omitted > 0 {
		message += "\n" + tr("This restore point is partial: %s were omitted during backup and cannot be restored.", countLabel(omitted, "source entry"))
	}
	return message
}

func (r *restoreViewState) confirmRestore() {
	if r.restore.Disabled() {
		return
	}
	destination := filepath.Clean(r.destination.Text)
	if err := confirmEmptyFolder(destination); err != nil {
		r.setMessage(err.Error())
		return
	}
	point, selection, history := r.selected, r.selectedPath, r.history
	paths := make([]string, 0, len(r.selectedPaths))
	for selected := range r.selectedPaths {
		paths = append(paths, selected)
	}
	slices.Sort(paths)
	source := selection
	if len(paths) > 0 {
		source = r.selection.Text
	}
	if source == "" {
		source = "Whole restore point"
	}
	message := tr("%s\n%s\n\nRestore to %s", r.snapshotText(point), source, destination)
	confirm := readout()
	confirm.SetText(message)
	title, action := tr("Restore this backup?"), tr("Restore")
	resuming := maint.HasRestoreMarker(destination)
	if resuming {
		title, action = tr("Resume interrupted restore?"), tr("Resume")
	}
	warning := readout()
	warning.SetText(restoreSafetyMessage(point, resuming))
	box := dialog.NewCustomConfirm(title, action, tr("Cancel"), container.NewVBox(confirm, widget.NewSeparator(), warning), func(yes bool) {
		if !yes {
			return
		}
		r.setMessage("")
		r.openResult.Hide()
		r.ui.actionWithCompletion("Restore", func() (string, error) {
			if history.Recovery != nil {
				var result string
				var err error
				if len(paths) > 0 {
					result, err = r.ui.service.RestoreOfflinePaths(history, point.ID, paths, destination)
				} else {
					result, err = r.ui.service.RestoreOffline(history, point.ID, selection, destination)
				}
				if _, partial := err.(maint.PartialRestoreError); err != nil && !partial && !errors.Is(err, context.Canceled) {
					err = errors.New(destinationError(*history.Recovery, err))
				}
				return result, err
			}
			if len(paths) > 0 {
				return r.ui.service.RestorePaths(point.ID, paths, destination)
			}
			return r.ui.service.Restore(point.ID, selection, destination)
		}, func() {
			r.openResult.OnTapped = func() { r.ui.openFolder(destination) }
			r.openResult.Show()
		})
	}, r.ui.window)
	box.Resize(fyne.NewSize(min(r.ui.window.Canvas().Size().Width-44, 590), min(r.ui.window.Canvas().Size().Height-50, 350)))
	box.Show()
}

func (u *desktopUI) openFolder(dir string) {
	location, err := url.Parse(storage.NewFileURI(dir).String())
	if err == nil {
		err = u.app.OpenURL(location)
	}
	if err != nil {
		u.message(tr("Open folder"), err)
	}
}
