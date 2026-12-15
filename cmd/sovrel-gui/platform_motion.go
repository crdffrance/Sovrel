package main

import (
	"context"
	"time"
)

type taskbarProgress struct {
	active, known bool
	percent       int
}

func (u *desktopUI) updateTaskbar(fraction float64, known, active bool) {
	state := taskbarProgress{active, known, int(100 * fraction)}
	if state == u.fx.taskbarState {
		return
	}
	u.fx.taskbarState = state
	u.paintTaskbar()
}
func (u *desktopUI) paintTaskbar() {
	p := u.fx.taskbarState
	if p.active && !p.known && (u.fx.choice != motionFluid || u.fx.systemReduced || !u.app.Settings().ShowAnimations()) {
		p.active = false
	}
	displayTaskbar(u.window, p)
}
func (u *desktopUI) watchDisplay(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			u.dispatch(func() {
				if ctx.Err() != nil || u.windowHidden {
					return
				}
				if u.tabs.SelectedIndex() == plansView && !u.planSummary.Hidden {
					u.refreshCountdown(now)
				}
			})
		}
	}
}
