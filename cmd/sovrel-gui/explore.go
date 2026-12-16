package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"sovrel.local/sovrel/internal/model"
)

func (r *restoreViewState) calendar() {
	dates := map[string]bool{}
	for _, p := range r.snapshots {
		dates[p.Created.Local().Format(time.DateOnly)] = true
	}
	day := r.selected.Created.Local()
	if day.IsZero() {
		day = time.Now()
	}
	month := time.Date(day.Year(), day.Month(), 1, 12, 0, 0, 0, time.Local)
	label := title("")
	grid := container.NewGridWithColumns(7)
	var box dialog.Dialog
	render := func() {
		label.SetText(month.Format("2006 · 01"))
		grid.RemoveAll()
		for _, day := range strings.Split(tr("Mo Tu We Th Fr Sa Su"), " ") {
			grid.Add(container.NewCenter(caption(day)))
		}
		for i := 0; i < (int(month.Weekday())+6)%7; i++ {
			grid.Add(caption(""))
		}
		for d := month; d.Month() == month.Month(); d = d.AddDate(0, 0, 1) {
			key := d.Format(time.DateOnly)
			button := widget.NewButton(d.Format("2"), func() { box.Hide(); r.dateFilter.SetText(key) })
			if !dates[key] {
				button.Disable()
			} else {
				button.Importance = widget.HighImportance
			}
			grid.Add(button)
		}
	}
	prev := widget.NewButtonWithIcon("", theme.NavigateBackIcon(), func() { month = month.AddDate(0, -1, 0); render() })
	next := widget.NewButtonWithIcon("", theme.NavigateNextIcon(), func() { month = month.AddDate(0, 1, 0); render() })
	all := widget.NewButton(tr("All dates"), func() { box.Hide(); r.dateFilter.SetText("") })
	render()
	box = dialog.NewCustom(tr("Restore points"), tr("Done"), container.NewVBox(container.NewBorder(nil, nil, prev, next, container.NewCenter(label)), grid, all), r.ui.window)
	box.Resize(fyne.NewSize(440, 440))
	box.Show()
}

func (r *restoreViewState) explore() {
	if !r.loaded || r.loading || r.selected.ID == "" {
		r.setMessage(tr("Load restore points before searching files."))
		return
	}
	point, h := r.selected, r.history
	var options []string
	var points []model.Snapshot
	for _, p := range r.snapshots {
		if p.ID != point.ID && p.Job == point.Job && p.Host == point.Host && p.Created.Before(point.Created) {
			points = append(points, p)
			options = append(options, r.snapshotText(p)+" · "+p.ID[:min(8, len(p.ID))])
		}
	}
	before := widget.NewSelect(options, nil)
	if len(options) > 0 {
		nearest := 0
		for idx, p := range points {
			if p.Created.After(points[nearest].Created) {
				nearest = idx
			}
		}
		before.SetSelectedIndex(nearest)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := container.NewStack()
	wait := r.ui.bar(true)
	wait.Hide()
	var box dialog.Dialog
	var stop context.CancelFunc
	var generation int
	show := func(obj fyne.CanvasObject) { result.RemoveAll(); result.Add(obj); wait.Hide() }
	run := func(work func(context.Context) (any, error), done func(any)) {
		if stop != nil {
			stop()
		}
		generation++
		id := generation
		op, end := context.WithTimeout(ctx, 2*time.Minute)
		stop = end
		wait.Show()
		go func() {
			defer end()
			v, err := work(op)
			r.ui.dispatch(func() {
				if ctx.Err() != nil || id != generation {
					return
				}
				wait.Hide()
				if err != nil {
					show(caption(r.errorText(err)))
					return
				}
				done(v)
			})
		}()
	}
	compare := widget.NewButton(tr("Compare"), func() {
		idx := before.SelectedIndex()
		if idx < 0 {
			return
		}
		run(func(ctx context.Context) (any, error) { return h.Compare(ctx, points[idx].ID, point.ID) }, func(v any) {
			d := v.(app.Differences)
			summary := tr("+ %d added   ~ %d changed   − %d missing", d.Added, d.Modified, d.Missing)
			if d.Partial {
				summary += "\n" + tr("Partial point. Missing entries may have been skipped.")
			}
			if len(d.Samples) < d.Added+d.Modified+d.Missing {
				summary += "\n" + tr("Showing the first 500 changes.")
			}
			lines := widget.NewList(func() int { return len(d.Samples) }, func() fyne.CanvasObject { return widget.NewLabel("") }, func(i int, o fyne.CanvasObject) { o.(*widget.Label).SetText(d.Samples[i]) })
			show(container.NewBorder(caption(summary), nil, nil, nil, lines))
		})
	})
	if len(options) == 0 {
		compare.Disable()
		before.Disable()
	}
	name := r.selectedPath
	versions := widget.NewButton(tr("File versions"), func() { box.Hide(); r.searchVersions(true) })
	preview := widget.NewButton(tr("Preview"), func() {
		run(func(ctx context.Context) (any, error) { return h.Preview(ctx, point.ID, name) }, func(v any) { show(previewContent(v.([]byte))) })
	})
	save := widget.NewButton(tr("Save a copy…"), func() {
		box.Hide()
		r.ui.chooseFolder(func(dir string) {
			input := field(path.Base(name))
			warning := readout()
			warning.SetText(tr("Existing files are kept. A number is added if the name is taken. Only file contents are restored."))
			dialog.NewCustomConfirm(tr("Save a copy…"), tr("Save"), tr("Cancel"), container.NewVBox(caption(dir), input, warning), func(ok bool) {
				if !ok {
					return
				}
				target, err := singleRestorePath(dir, input.Text)
				if err != nil {
					r.setMessage(err.Error())
					return
				}
				r.openResult.Hide()
				r.ui.actionWithCompletion("Restore", func() (string, error) {
					return r.ui.service.runAt(context.Background(), h.ConfigPath, "restore", point.ID, "--path", name, "--save-as", target, "--keep-both")
				}, func() { r.openResult.OnTapped = func() { r.ui.openFolder(dir) }; r.openResult.Show() })
			}, r.ui.window).Show()
		})
	})
	if h.Recovery != nil || h.FromReplica {
		save.Hide()
	}
	if name == "" || r.folders[name] {
		save.Disable()
		versions.Disable()
		preview.Disable()
	}
	resume := widget.NewButton(tr("Resume interrupted restore"), func() {
		run(func(context.Context) (any, error) { return h.ResumeTicket() }, func(v any) {
			t := v.(app.RestoreTicket)
			for _, p := range r.snapshots {
				if p.ID == t.Snapshot {
					box.Hide()
					r.resume(t, p)
					return
				}
			}
			show(caption(tr("Refresh the restore points and try again.")))
		})
	})
	if h.Recovery != nil || h.FromReplica {
		resume.Hide()
	}
	mount := widget.NewButton(tr("Mount read-only"), func() {
		box.Hide()
		r.ui.chooseFolder(func(parent string) {
			notice := tr("Choose a folder outside the sources. Requires rclone and a filesystem driver. Symbolic links are hidden. Cancel to disconnect the volume.")
			if runtime.GOOS == "darwin" {
				notice = tr("macOS opens this volume read-only. Symbolic links are hidden. Cancel to disconnect the volume.")
			}
			newConfirmation(tr("Mount read-only"), notice, func(ok bool) {
				if !ok {
					return
				}
				r.ui.action("Mount read-only", func() (string, error) {
					ctx, finish := r.ui.service.mountContext()
					defer finish()
					err := h.Mount(ctx, point.ID, parent, func(target string) {
						r.ui.dispatch(func() { r.ui.progressText.SetText(tr("Read-only volume") + " · " + target) })
					})
					if errors.Is(err, context.Canceled) {
						return "", nil
					}
					return "", err
				})
			}, r.ui.window).Show()
		})
	})
	header := container.NewVBox(container.NewBorder(nil, nil, nil, mount, title(r.snapshotText(point))), container.NewBorder(nil, nil, nil, compare, before), caption(name), actionRow(versions, preview, save, resume), wait)
	show(caption(tr("Select an earlier point to compare, or select a file in the tree to see its versions and preview.")))
	box = r.ui.panel("Explore…", container.NewBorder(header, nil, nil, nil, result))
	box.SetOnClosed(func() {
		cancel()
		if stop != nil {
			stop()
		}
		wait.Hide()
	})
}
func (r *restoreViewState) resume(t app.RestoreTicket, point model.Snapshot) {
	selection := t.Path
	if len(t.Paths) > 0 {
		selection = strings.Join(t.Paths, "\n")
	}
	if selection == "" {
		selection = tr("Whole restore point")
	}
	msg := fmt.Sprintf("%s\n%s\n%s\n\n%s", r.snapshotText(point), selection, t.Destination, restoreSafetyMessage(point, true))
	text := readout()
	text.SetText(msg)
	d := dialog.NewCustomConfirm(tr("Resume interrupted restore?"), tr("Resume"), tr("Cancel"), container.NewVScroll(text), func(ok bool) {
		if !ok {
			return
		}
		r.ui.actionWithCompletion("Restore", func() (string, error) {
			if len(t.Paths) > 0 {
				return r.ui.service.RestorePaths(t.Snapshot, t.Paths, t.Destination)
			}
			return r.ui.service.Restore(t.Snapshot, t.Path, t.Destination)
		}, func() { r.openResult.OnTapped = func() { r.ui.openFolder(t.Destination) }; r.openResult.Show() })
	}, r.ui.window)
	d.Resize(fyne.NewSize(540, 370))
	d.Show()
}

func singleRestorePath(dir, name string) (string, error) {
	if !filepath.IsAbs(dir) || !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." || strings.TrimSpace(name) == "" || strings.ContainsAny(name, "/\\:\x00\r\n") {
		return "", fmt.Errorf("%s", tr("Choose a file name without a path."))
	}
	return filepath.Join(dir, name), nil
}

func previewContent(b []byte) fyne.CanvasObject {
	if cfg, kind, e := image.DecodeConfig(bytes.NewReader(b)); e == nil && (kind == "png" || kind == "jpeg") && cfg.Width > 0 && cfg.Height > 0 && cfg.Width <= 4000000/cfg.Height {
		if im, _, err := image.Decode(bytes.NewReader(b)); err == nil {
			picture := canvas.NewImageFromImage(im)
			picture.FillMode = canvas.ImageFillContain
			return picture
		}
	}
	if bytes.HasPrefix(b, []byte("PK\x03\x04")) {
		if data := officePreview(b); len(data) > 0 {
			b = data
		}
	}
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return caption(tr("Preview supports UTF-8 text, PNG and JPEG files up to 1 MiB."))
	}
	if len(b) > 16384 {
		b = append(bytes.ToValidUTF8(b[:16384], nil), []byte("\n…")...)
	}
	text := widget.NewLabel(string(b))
	text.Wrapping = fyne.TextWrapBreak
	return container.NewVScroll(text)
}
