package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"testing"
)

func TestEditSourceExclusions(t *testing.T) {
	u := testDesktop(t)
	var saved []string
	u.editExclusions(app.DesktopSource{Path: "source", Exclude: []string{"**/old"}}, func(v []string) { saved = v })
	canvas := u.window.Canvas()
	input := journeyDialogObject(canvas, func(o fyne.CanvasObject) bool { e, ok := o.(*widget.Entry); return ok && e.MultiLine })
	if input == nil || input.(*widget.Entry).Text != "**/old" {
		t.Fatal("missing existing exclusions")
	}
	input.(*widget.Entry).SetText("**/new\ncache/**\n**/new\n")
	test.Tap(journeyDialogButton(canvas, "Save"))
	if len(saved) != 2 || saved[0] != "**/new" || saved[1] != "cache/**" {
		t.Fatal(saved)
	}
}
func TestShutdownWaitsForMount(t *testing.T) {
	var service Service
	ctx, finish := service.mountContext()
	done := make(chan struct{})
	go func() { service.shutdown(); close(done) }()
	<-ctx.Done()
	select {
	case <-done:
		t.Fatal("quit before detach")
	default:
	}
	finish()
	<-done
}
