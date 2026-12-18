package main

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
	"testing"
	"time"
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
func TestMaintenanceOnlyAgent(t *testing.T) {
	for _, pair := range [][2]string{{"off", "7d"}, {"7d", "off"}, {"7d", "7d"}, {"off", "off"}} {
		state := app.DesktopPlanState{BackupInterval: "off", VerifyInterval: pair[0], PruneInterval: pair[1]}
		if missingScheduledAgent(state, time.Now()) != (pair[0] != "off" || pair[1] != "off") {
			t.Fatal(pair)
		}
	}
}
func TestShutdownWaitsForManualOperation(t *testing.T) {
	var service Service
	ctx, finish := service.operationContext(t.Context())
	done := make(chan struct{})
	go func() { service.shutdown(); close(done) }()
	<-ctx.Done()
	select {
	case <-done:
		t.Fatal("quit before lock release")
	default:
	}
	finish()
	<-done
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
