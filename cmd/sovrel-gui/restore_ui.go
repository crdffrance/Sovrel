package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
)

type restoreViewState struct {
	pendingHit                          *app.RestoreSearchResult
	totals                              map[string]selectionSize
	form                                *fyne.Container
	body, filePanel                     *fyne.Container
	ui                                  *desktopUI
	treeArrival                         entrance
	reading                             *motionBar
	recovery                            *app.DesktopSetup
	history                             app.DesktopHistory
	loaded, loading                     bool
	requestID, entryID                  uint64
	stopHistory, stopEntries            context.CancelFunc
	snapshots, filtered                 []model.Snapshot
	ambiguousSnapshots                  map[string]bool
	selected                            model.Snapshot
	entries                             []app.RestoreEntry
	children                            map[string][]string
	folders                             map[string]bool
	selectedPath                        string
	selectedPaths                       map[string]bool
	pickRequired                        bool
	entriesReady                        bool
	browsePages                         []app.RestoreCursor
	nextPage                            app.RestoreCursor
	previousPage, forwardPage, stopPage *widget.Button
	limited                             bool
	restoreRate                         int64

	footer, historyIndicator                                                                                       *fyne.Container
	historyWait                                                                                                    *motionBar
	heading, message, contents, selection                                                                          *widget.Label
	timeline                                                                                                       *widget.List
	tree                                                                                                           *widget.Tree
	dateFilter, fileFilter, destination                                                                            *widget.Entry
	replaySQL, restore, addSelection, clearSelection, openRecovery, endRecovery, editRecovery, refresh, openResult *widget.Button
	omittedFiles                                                                                                   *widget.Button
}

func (u *desktopUI) restorePage() fyne.CanvasObject {
	r := &restoreViewState{ui: u}
	u.restore = r
	r.heading, r.message, r.contents, r.selection = headline(tr("Restore")), readout(), caption(""), caption("")
	r.message.Hide()
	r.contents.Hide()
	r.selection.SetText(tr("Whole restore point"))
	r.selection.Truncation = fyne.TextTruncateEllipsis
	r.selection.Wrapping = fyne.TextWrapOff
	r.dateFilter, r.fileFilter, r.destination = field(""), field(""), field("")
	r.dateFilter.SetPlaceHolder(tr("Filter by date, folder or computer"))
	r.fileFilter.SetPlaceHolder(tr("Find a file or folder in this backup"))
	r.destination.SetPlaceHolder(tr("Choose a new, empty folder"))
	r.timeline = widget.NewList(func() int { return len(r.filtered) }, func() fyne.CanvasObject {
		return newTimelineRow()
	}, func(index int, object fyne.CanvasObject) {
		point := r.filtered[index]
		date, details, _ := strings.Cut(r.snapshotText(point), " · ")
		if point.OmittedEntries() != 0 {
			date += " · " + tr("Partial")
		}
		object.(*timelineRow).update(date, details, point.OmittedEntries() != 0)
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
	r.tree.OnBranchOpened = func(id string) {
		if id != "" && r.entriesReady {
			r.treeArrival.play(u)
		}
	}
	r.tree.OnSelected = func(id widget.TreeNodeID) {
		r.selectedPath = id
		r.pickRequired = false
		r.showSelection()
		r.updateButtons()
	}
	r.dateFilter.OnChanged = func(string) { r.filterSnapshots() }
	r.fileFilter.OnChanged = func(string) {
		if r.selected.ID != "" && (r.limited || !r.entriesReady || r.stopEntries != nil) {
			r.browsePages = nil
			r.browse(true)
		} else {
			r.renderTree()
		}
	}
	r.previousPage = widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() {
		if len(r.browsePages) > 0 {
			r.browsePages = r.browsePages[:len(r.browsePages)-1]
			r.browse(false)
		}
	})
	r.forwardPage = widget.NewButtonWithIcon("", theme.NavigateNextIcon(), func() {
		r.browsePages = append(r.browsePages, r.nextPage)
		r.browse(false)
	})
	r.stopPage = widget.NewButton(tr("Cancel"), func() { r.cancelReads(); r.stopPage.Hide(); r.describe(tr("Cancelled")) })
	r.stopPage.Hide()
	r.forwardPage.Hide()
	r.previousPage.Hide()
	r.destination.OnChanged = func(string) { r.updateButtons() }
	r.restore = widget.NewButtonWithIcon(tr("Restore files"), theme.DownloadIcon(), r.confirmRestore)
	r.restore.Importance = widget.HighImportance
	r.replaySQL = widget.NewButton(tr("Prepare SQL"), nil)
	r.openResult = widget.NewButton(tr("Open restored folder"), nil)
	r.openResult.Hide()
	r.replaySQL.Hide()
	r.clearSelection = widget.NewButton(tr("Select whole backup"), func() {
		r.tree.UnselectAll()
		r.selectedPath = ""
		r.selectedPaths = nil
		r.pickRequired = false
		r.fileFilter.SetText("")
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
		if r.selectedPaths[r.selectedPath] {
			delete(r.selectedPaths, r.selectedPath)
			r.tree.UnselectAll()
			r.selectedPath = ""
			r.pickRequired = len(r.selectedPaths) == 0
		} else {
			r.selectedPaths[r.selectedPath] = true
		}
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
	r.historyWait = u.bar(true)
	r.historyWait.Hide()
	r.historyIndicator = container.NewVBox(caption(tr("Loading restore points…")), progressTrack(r.historyWait))
	r.historyIndicator.Hide()
	points := container.NewBorder(container.NewVBox(iconTitle(theme.HistoryIcon(), tr("Restore points")), container.NewBorder(nil, nil, nil, widget.NewButtonWithIcon("", theme.CalendarIcon(), r.calendar), r.dateFilter), r.historyIndicator), nil, nil, nil, r.timeline)
	fileHeading := container.NewBorder(nil, nil, title(tr("Files in this backup")), r.omittedFiles)
	r.reading = u.bar(true)
	r.filePanel = container.NewBorder(container.NewVBox(fileHeading, container.NewBorder(nil, nil, nil, container.NewHBox(r.stopPage, r.previousPage, r.forwardPage), r.fileFilter), r.contents, progressTrack(r.reading)),
		actionRow(r.addSelection, r.clearSelection, widget.NewButton(tr("Explore…"), r.explore)), nil, nil, r.treeArrival.wrap(r.tree))
	panels := container.NewHSplit(card(points), card(r.filePanel))
	panels.SetOffset(0.36)
	r.form = card(container.NewVBox(
		widget.NewForm(formItem(tr("Restore to"), container.NewBorder(nil, nil, nil, choose, r.destination))),
		container.NewBorder(nil, nil, container.NewHBox(r.restore, r.openResult, r.replaySQL), nil, r.selection),
	))
	r.footer = container.NewVBox(r.form)
	r.updateButtons()
	r.body = container.NewBorder(container.NewVBox(heading, r.message), r.footer, nil, nil, panels)
	return container.NewPadded(r.body)
}

func (r *restoreViewState) searchAcrossDates() { r.searchVersions(false) }
func (r *restoreViewState) searchVersions(exact bool) {
	if !r.loaded || r.loading {
		r.setMessage(tr("Load restore points before searching files."))
		return
	}
	all := widget.NewCheck(tr("Search all plans"), nil)
	if exact || r.recovery != nil || r.history.FromReplica {
		all.Hide()
	}
	query := field("")
	query.SetPlaceHolder(tr("File name or path"))
	status := readout()
	status.SetText(tr("Searches files in every restore point. This may take a while for a large repository."))
	wait := r.ui.bar(true)
	wait.Hide()
	results := []app.RestoreSearchResult{}
	list := widget.NewList(func() int { return len(results) }, func() fyne.CanvasObject {
		return newSummaryRow()
	}, func(index int, object fyne.CanvasObject) {
		item := results[index]
		source := r.sourceLabel(item.Snapshot.Job)
		if item.Plan != "" {
			source = r.ui.restorePlanName(item.Plan) + " · " + item.Snapshot.Job
		}
		object.(*summaryRow).set(item.Path, dateTime(item.Snapshot.Created)+" · "+source+" · "+displayBytes(item.Size))
	})
	var box dialog.Dialog
	var stopSearch context.CancelFunc
	list.OnSelected = func(index int) {
		if index < 0 || index >= len(results) {
			return
		}
		item := results[index]
		box.Hide()
		if item.Plan != "" && item.Plan != r.ui.service.selectedPlan() {
			r.ui.selectPlan(item.Plan)
			if r.ui.service.selectedPlan() == item.Plan {
				r.pendingHit = &item
			}
			return
		}
		r.pendingHit = &item
		r.focusHit()
	}
	scope := r.selected
	search := widget.NewButton(tr("Search"), nil)
	search.OnTapped = func() {
		if query.Text == "" || !exact && strings.TrimSpace(query.Text) == "" {
			status.SetText(tr("Enter a file name to search."))
			return
		}
		search.Disable()
		wait.Show()
		status.SetText(tr("Searching restore points…"))
		history, needle := r.history, query.Text
		across := all.Visible() && all.Checked
		list.UnselectAll()
		results = nil
		list.Refresh()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		stopSearch = cancel
		go func() {
			defer cancel()
			var found []app.RestoreSearchResult
			var err error
			if across {
				found, err = app.SearchAllPlans(ctx, app.DefaultConfigPath(), needle)
			} else if exact {
				found, err = history.FileVersions(ctx, scope, needle)
			} else {
				found, err = history.SearchRestoreFiles(ctx, needle, 250)
			}
			r.ui.dispatch(func() {
				wait.Hide()
				search.Enable()
				if err != nil {
					if across && len(found) > 0 {
						results = found
						list.Refresh()
						status.SetText(tr("Some plans were unavailable. Results are incomplete."))
						return
					}
					status.SetText(r.errorText(err))
					return
				}
				results = found
				list.Refresh()
				status.SetText(versionCountLabel(len(found), exact))
			})
		}()
	}
	query.OnSubmitted = func(string) { search.OnTapped() }
	box = dialog.NewCustom(tr("Find a file across dates"), tr("Done"), container.NewBorder(container.NewVBox(query, container.NewHBox(search, all), status, wait), nil, nil, nil, list), r.ui.window)
	box.SetOnClosed(func() {
		wait.Hide()
		if stopSearch != nil {
			stopSearch()
		}
	})
	box.Resize(fyne.NewSize(min(r.ui.window.Canvas().Size().Width-44, 800), min(r.ui.window.Canvas().Size().Height-50, 580)))
	box.Show()
	if exact {
		query.SetText(r.selectedPath)
		query.Disable()
		search.OnTapped()
	}
}

func (r *restoreViewState) setMessage(message string) {
	r.message.SetText(message)
	if message == "" {
		r.message.Hide()
	} else {
		r.message.Show()
	}
	// The message sits above the split pane. Fyne can repaint the label
	// without moving its siblings when the window size stays unchanged.
	r.body.Refresh()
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
		r.reading.Hide()
		if r.stopPage != nil {
			r.stopPage.Hide()
		}
		r.entryID++
	}
}

func (r *restoreViewState) resetPlan() {
	r.pendingHit = nil
	r.cancelReads()
	if r.recovery != nil {
		r.recovery.SecretAccessKey, r.recovery.SMBPassword = "", ""
	}
	r.recovery = nil
	r.history = app.DesktopHistory{}
	r.openRecovery.Show()
	r.endRecovery.Hide()
	r.editRecovery.Hide()
	r.heading.SetText(tr("Restore"))
	r.clearHistory()
	r.dateFilter.SetText("")
	r.fileFilter.SetText("")
}

func (r *restoreViewState) openReplica(config string) {
	r.resetPlan()
	r.history = app.DesktopHistory{ConfigPath: config, FromReplica: true}
	r.heading.SetText(tr("Restore from second copy"))
	r.openRecovery.Hide()
	r.endRecovery.Show()
	r.ui.tabs.SelectIndex(restoreView)
	r.ensureHistory()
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
	r.replaySQL.Hide()
	r.destination.SetText("")
	r.updateButtons()
}

func (r *restoreViewState) describe(text string) {
	r.contents.SetText(text)
	if text == "" {
		r.contents.Hide()
	} else {
		r.contents.Show()
	}
	r.filePanel.Refresh()
}
func (r *restoreViewState) clearEntries() {
	r.reading.Hide()
	r.totals = nil
	r.browsePages = nil
	r.limited = false
	r.previousPage.Hide()
	r.forwardPage.Hide()
	r.stopPage.Hide()
	r.entries, r.children, r.folders = nil, nil, nil
	r.entriesReady = false
	r.selectedPath = ""
	r.selectedPaths = nil
	r.pickRequired = false
	r.tree.UnselectAll()
	r.tree.CloseAllBranches()
	r.tree.Refresh()
	r.describe("")
	r.selection.SetText(tr("Whole restore point"))
	r.updateButtons()
}

type selectionSize struct{ count, size int64 }

// Build once with the manifest, not on each click in a large tree.
func indexSizes(entries []app.RestoreEntry) map[string]selectionSize {
	index := make(map[string]selectionSize, len(entries))
	for _, entry := range entries {
		if entry.Kind != "file" {
			continue
		}
		for name := entry.Path; ; {
			n := index[name]
			n.count++
			n.size += entry.Size
			index[name] = n
			if name == "" {
				break
			}
			name = archiveParent(name)
		}
	}
	return index
}
func archiveParent(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[:i]
	}
	return ""
}
func (r *restoreViewState) showSelection() {
	if !r.entriesReady {
		return
	}
	if r.limited {
		switch {
		case r.needsSelection():
			r.selection.SetText(tr("Select a file or folder to restore."))
		case len(r.selectedPaths) > 0:
			r.selection.SetText(tr("Selection") + " · " + countLabel(int64(len(r.selectedPaths)), "source entry"))
		case r.selectedPath != "":
			r.selection.SetText(r.selectedPath)
		default:
			r.selection.SetText(tr("Whole restore point"))
		}
		return
	}
	if r.totals == nil {
		r.totals = indexSizes(r.entries)
	}
	selectedPaths := r.selectedPaths
	var count, size int64
	if len(selectedPaths) == 0 {
		size = r.totals[r.selectedPath].size
	} else {
	next:
		for name := range selectedPaths {
			for ancestor := archiveParent(name); ancestor != ""; ancestor = archiveParent(ancestor) {
				if selectedPaths[ancestor] {
					continue next
				}
			}
			count += r.totals[name].count
			size += r.totals[name].size
		}
	}
	switch {
	case r.needsSelection():
		r.selection.SetText(tr("Select a file or folder to restore."))
		return
	case len(selectedPaths) == 0 && r.selectedPath == "":
		r.selection.SetText(tr("Whole restore point") + " · " + displayBytes(size))
	case len(selectedPaths) == 0:
		r.selection.SetText(path.Base(r.selectedPath) + " · " + displayBytes(size))
	default:
		r.selection.SetText(tr("Selection") + " · " + countLabel(count, "file") + " · " + displayBytes(size))
	}
	if r.restoreRate > 0 && size >= r.restoreRate {
		r.selection.SetText(r.selection.Text + " · ≈ " + (time.Duration(size/r.restoreRate) * time.Second).String())
	}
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
	if !r.history.FromReplica && r.recovery == nil && (data.NeedsSetup || data.Config == "") {
		r.setMessage(tr("Choose Open backup… to find an existing backup, or create a plan in Plans."))
		return
	}
	r.cancelReads()
	unlocked := r.history.UnlockedVault
	if !r.history.FromReplica {
		r.history = app.DesktopHistory{ConfigPath: data.Config}
	}
	if r.recovery != nil {
		// A copy gives the asynchronous reader its own credentials while the
		// UI remains free to close the recovery session.
		copy := *r.recovery
		r.history.Recovery = &copy
		r.history.UnlockedVault = unlocked
	}
	r.history = r.history.WithSearchIndex()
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
				r.historyFailed(err)
				return
			}
			if len(points) != 0 && !history.FromReplica && r.recovery == nil && points[0].Created.After(r.ui.latest[data.Config].Created) {
				r.ui.latest[data.Config] = points[0]
			}
			r.showSnapshots(points)
		})
	}()
}

func (r *restoreViewState) historyFailed(err error) {
	// A failed refresh must not leave the previous list selectable.
	r.loaded = false
	r.pendingHit = nil
	r.setSnapshots(nil)
	r.filterSnapshots()
	r.ui.log(tr("Restore points") + " · " + r.errorText(err))
	r.setMessage(tr("Could not load restore points. Check the connection and refresh.") + " " + tr("See Activity for details."))
}

func (r *restoreViewState) showSnapshots(points []model.Snapshot) {
	r.loaded = true
	r.setSnapshots(points)
	message := ""
	if len(points) == 0 {
		message = tr("No restore points are available yet.")
	} else if r.history.FromReplica || r.recovery != nil {
		message = countLabel(int64(len(points)), "restore point") + " · " + tr("Read-only access")
	}
	r.setMessage(message)
	if r.pendingHit != nil {
		r.focusHit()
		return
	}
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
	label := dateTime(snapshot.Created) + snapshot.Created.Local().Format(":05") + " · " + r.sourceLabel(snapshot.Job) + " · " + snapshot.Host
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
	query := app.RestoreSearchText(strings.TrimSpace(r.dateFilter.Text))
	r.filtered = nil
	selectedIndex := -1
	for _, point := range r.snapshots {
		text := app.RestoreSearchText(r.snapshotText(point) + " " + point.Created.Local().Format("2006-01-02") + " " + point.ID)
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
			r.reading.Hide()
			r.entryID++
		}
		if len(r.snapshots) != 0 {
			r.describe(tr("No restore points match this filter."))
		}
		return
	}
	if selectedIndex < 0 {
		selectedIndex = 0
	}
	r.timeline.Select(selectedIndex)
}

func (r *restoreViewState) selectSnapshot(point model.Snapshot) {
	if r.pendingHit != nil && point.ID != r.pendingHit.Snapshot.ID {
		r.pendingHit = nil
	}
	if r.selected.ID != point.ID {
		r.selected = point
		r.clearEntries()
		r.loadEntries()
	}
}

func (r *restoreViewState) loadEntries() { r.browse(false) }
func (r *restoreViewState) browse(debounce bool) {
	if r.stopEntries != nil {
		r.stopEntries()
	}
	id := r.selected.ID
	if id == "" {
		return
	}
	r.entryID++
	entryID := r.entryID
	var start app.RestoreCursor
	if n := len(r.browsePages); n > 0 {
		start = r.browsePages[n-1]
	}
	query := strings.TrimSpace(r.fileFilter.Text)
	r.entriesReady = false
	r.previousPage.Hide()
	r.forwardPage.Hide()
	r.stopPage.Show()
	if r.selectedPath != "" {
		r.pickRequired = true
		r.selectedPath = ""
	}
	r.tree.UnselectAll()
	r.children, r.folders = nil, nil
	r.tree.Refresh()
	r.updateButtons()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	r.stopEntries = cancel
	r.reading.Show()
	r.describe(tr("Reading the restore point…"))
	history := r.history
	go func() {
		defer cancel()
		if debounce {
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
		window, err := history.BrowseWindow(ctx, id, query, start)
		entries := window.Entries
		limited := window.More || start != (app.RestoreCursor{}) || query != ""
		rate := history.RestoreRate()
		var totals map[string]selectionSize
		if err == nil && !limited {
			totals = indexSizes(entries)
		}
		r.ui.dispatch(func() {
			if entryID != r.entryID || r.selected.ID != id {
				return
			}
			r.stopEntries = nil
			r.stopPage.Hide()
			r.reading.Hide()
			if err != nil {
				r.ui.log(tr("Files in this backup") + " · " + r.errorText(err))
				r.describe(tr("Could not read the backup. Refresh to try again.\n%s", tr("See Activity for details.")))
				return
			}
			r.restoreRate = rate
			r.limited = limited
			r.nextPage = window.Next
			if window.More {
				r.forwardPage.Show()
			}
			if len(r.browsePages) > 0 {
				r.previousPage.Show()
			}
			r.totals = totals
			r.entries, r.entriesReady = entries, true
			r.showSelection()
			r.renderTree()
			r.selectHitPath()
			if window.More || len(r.browsePages) > 0 {
				r.describe(tr("Page %d · Select a folder to restore all its contents.", len(r.browsePages)+1))
			}
			r.treeArrival.play(r.ui)
		})
	}()
}

func (r *restoreViewState) renderTree() {
	if !r.entriesReady {
		return
	}
	children, folders := restoreTree(r.entries, r.fileFilter.Text)
	r.children, r.folders = children, folders
	// A filtered-out highlight must never revert to restoring the whole point.
	// Explicit additions to the selection survive a search for another file.
	if name := r.selectedPath; name != "" && !slices.Contains(children[archiveParent(name)], name) {
		r.tree.UnselectAll()
		r.selectedPath = ""
		r.pickRequired = true
	}
	r.tree.Refresh()
	r.showSelection()
	if len(children[""]) == 0 && r.fileFilter.Text != "" {
		r.describe(tr("No matching files or folders."))
	} else {
		r.describe("")
	}
	r.updateButtons()
}

func restoreTree(entries []app.RestoreEntry, filter string) (map[string][]string, map[string]bool) {
	needle := app.RestoreSearchText(strings.TrimSpace(filter))
	children := make(map[string][]string)
	folders := make(map[string]bool)
	seen := make(map[string]bool)
	for _, entry := range entries {
		if needle != "" && !strings.Contains(app.RestoreSearchText(entry.Path), needle) {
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

func (r *restoreViewState) needsSelection() bool {
	return r.selectedPath == "" && len(r.selectedPaths) == 0 && (r.pickRequired || strings.TrimSpace(r.fileFilter.Text) != "")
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
	if r.ui.busy || r.loading || !r.entriesReady || r.selected.ID == "" || !filepath.IsAbs(r.destination.Text) || r.needsSelection() {
		r.restore.Disable()
	} else {
		r.restore.Enable()
	}
	if r.selectedPath == "" && len(r.selectedPaths) == 0 && !r.needsSelection() {
		r.clearSelection.Disable()
	} else {
		r.clearSelection.Enable()
	}
	label := tr("Add to restore")
	if r.selectedPaths[r.selectedPath] {
		label = tr("Deselect")
	}
	if r.addSelection.Text != label {
		r.addSelection.SetText(label)
	}
	if r.selectedPath == "" || r.ui.busy || !r.entriesReady {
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
	label := tr("%s omitted when this point was saved.", countLabel(point.OmittedEntries(), "source entry"))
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
	if r.restore.Disabled() || r.needsSelection() {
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
	if len(paths) > 0 || source == "" {
		source = r.selection.Text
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
	body := container.NewVBox(confirm, widget.NewSeparator(), warning)
	if len(paths) > 0 {
		// Keep the full set accessible without constructing thousands of labels.
		selectionList := widget.NewList(func() int { return len(paths) }, func() fyne.CanvasObject {
			item := widget.NewLabel("")
			item.Truncation = fyne.TextTruncateEllipsis
			return item
		}, func(i int, o fyne.CanvasObject) { o.(*widget.Label).SetText(paths[i]) })
		detail := caption("")
		detail.Wrapping = fyne.TextWrapBreak
		selectionList.OnSelected = func(i int) { detail.SetText(paths[i]) }
		body.Add(container.NewGridWrap(fyne.NewSize(460, min(116, float32(len(paths))*40)), selectionList))
		body.Add(detail)
	}
	if strings.TrimSpace(r.fileFilter.Text) != "" && (r.folders[selection] || len(paths) > 0) {
		body.Add(caption(tr("Selected folders include all their contents, even files hidden by the filter.")))
	}
	migrate := widget.NewCheck(tr("Set up backups on this computer after restoring"), nil)
	if history.Recovery != nil && !resuming && selection == "" && len(paths) == 0 && point.OmittedEntries() == 0 {
		body.Add(widget.NewSeparator())
		body.Add(migrate)
		body.Add(caption(tr("Start a separate plan for the restored folder. Choose a new destination and schedule. The original backup stays unchanged.")))
	}
	box := dialog.NewCustomConfirm(title, action, tr("Cancel"), container.NewVScroll(body), func(yes bool) {
		if !yes {
			return
		}
		r.setMessage("")
		r.ui.actionWithCompletion("Restore", func() (string, error) {
			if history.FromReplica || history.Recovery != nil {
				var result string
				var err error
				if len(paths) > 0 {
					result, err = r.ui.service.RestoreOfflinePaths(history, point.ID, paths, destination)
				} else {
					result, err = r.ui.service.RestoreOffline(history, point.ID, selection, destination)
				}
				if _, partial := err.(maint.PartialRestoreError); history.Recovery != nil && err != nil && !partial && !errors.Is(err, context.Canceled) {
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
			if migrate.Checked {
				r.ui.protectRestoredFolder(destination)
			}
			if isRestoredArchive(destination) {
				r.replaySQL.OnTapped = func() { r.prepareSQL(destination) }
				r.replaySQL.Show()
			}
		})
	}, r.ui.window)
	box.Resize(fyne.NewSize(min(r.ui.window.Canvas().Size().Width-44, 590), min(r.ui.window.Canvas().Size().Height-50, 437)))
	box.Show()
}

// Do not clone the old machine's privileged configuration, credentials or
// cleanup schedule. The new plan is written only on wizard confirmation.
func (u *desktopUI) protectRestoredFolder(destination string) {
	config := app.DefaultConfigPath()
	if u.wizard != nil || u.recoveryWizard != nil {
		return
	}
	if !u.canCreatePlan() {
		return
	}
	name := ""
	if needed, reconnect := setupState(config); needed && !app.PlanRemoved(config) {
		if _, err := os.Lstat(config); reconnect || !errors.Is(err, os.ErrNotExist) {
			dialog.ShowInformation(tr("Create a backup plan"), tr("Finish setting up the existing plan first. Your restored files are ready."), u.window)
			return
		}
		name = "default"
	}
	u.showWizard(name, false)
	u.wizard.addFolder(destination)
	u.wizard.automatic.SetChecked(false)
	u.wizard.prune.SetText(scheduleLabel("off", false))
}

func (u *desktopUI) openFolder(dir string) {
	if !filepath.IsAbs(dir) {
		u.message(tr("Open folder"), errors.New(tr("Choose an existing folder or enter its full path.")))
		return
	}
	info, err := os.Stat(dir)
	if err == nil && !info.IsDir() {
		err = errors.New(tr("Choose an existing folder or enter its full path."))
	}
	if err == nil {
		err = u.revealDirectory(dir)
	}
	if err != nil {
		u.message(tr("Open folder"), err)
	}
}

func isRestoredArchive(dir string) bool {
	for _, file := range []string{"replay.json", "base.sql"} {
		st, e := os.Lstat(filepath.Join(dir, file))
		if e != nil || !st.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func (r *restoreViewState) prepareSQL(dir string) {
	message := readout()
	message.SetText(tr("Creates a new SQL file for an isolated import. No database is modified."))
	until := field("")
	until.SetPlaceHolder("2026-01-31T12:30:00Z")
	until.Disable()
	latest := widget.NewCheck(tr("Include all closed logs"), func(v bool) {
		if v {
			until.Disable()
		} else {
			until.Enable()
		}
	})
	latest.SetChecked(true)
	dest := field(filepath.Join(dir, "recovery.sql"))
	choose := widget.NewButton(tr("Choose folder"), func() { r.ui.chooseFolder(func(folder string) { dest.SetText(filepath.Join(folder, "recovery.sql")) }) })
	form := container.NewVBox(message, latest, widget.NewForm(formItem(tr("Stop before"), until), formItem(tr("SQL file"), container.NewBorder(nil, nil, nil, choose, dest))))
	box := dialog.NewCustomConfirm(tr("Point-in-time recovery"), tr("Prepare SQL"), tr("Cancel"), form, func(ok bool) {
		if !ok {
			return
		}
		args := []string{"database", "replay", "--from", dir, "--to", dest.Text}
		if latest.Checked {
			args = append(args, "--latest-closed")
		} else {
			args = append(args, "--until", strings.TrimSpace(until.Text))
		}
		r.ui.action("Prepare SQL", func() (string, error) { return r.ui.service.run(context.Background(), args...) })
	}, r.ui.window)
	box.Resize(fyne.NewSize(min(600, r.ui.window.Canvas().Size().Width-50), 310))
	box.Show()
}

func (r *restoreViewState) focusHit() {
	hit := r.pendingHit
	if hit == nil {
		return
	}
	// Prevent automatic selection of the first row while changing filters.
	r.pendingHit = nil
	r.dateFilter.SetText("")
	r.fileFilter.SetText(hit.Path)
	r.filterSnapshots()
	for i, point := range r.filtered {
		if point.ID != hit.Snapshot.ID {
			continue
		}
		r.pendingHit = hit
		r.selectedPaths = nil
		r.timeline.Select(i)
		r.selectHitPath()
		return
	}
	r.setMessage(tr("Refresh the restore points and try again."))
}

func (r *restoreViewState) selectHitPath() {
	hit := r.pendingHit
	if hit == nil || !r.entriesReady || hit.Snapshot.ID != r.selected.ID {
		return
	}
	r.pendingHit = nil
	for _, e := range r.entries {
		if e.Path != hit.Path {
			continue
		}
		var parents []string
		for p := path.Dir(e.Path); p != "." && p != "/" && p != ""; p = path.Dir(p) {
			parents = append(parents, p)
		}
		slices.Reverse(parents)
		for _, p := range parents {
			r.tree.OpenBranch(p)
		}
		r.tree.Select(e.Path)
		return
	}
	r.setMessage(tr("Refresh the restore points and try again."))
}
