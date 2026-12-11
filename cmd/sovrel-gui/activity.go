package main

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/app"
)

const maxActivityText = 128 << 10
const maxSessionLog = 1 << 20

type activityWriter struct {
	mu      sync.Mutex
	text    string
	partial string
	emit    func(string)
}

func (w *activityWriter) LiveProgress() bool { return true }

func (w *activityWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	content := string(data)
	w.text += content
	if len(w.text) > maxActivityText {
		w.text = w.text[len(w.text)-maxActivityText:]
	}
	w.partial += content
	for index := strings.IndexByte(w.partial, '\n'); index >= 0; index = strings.IndexByte(w.partial, '\n') {
		line := strings.TrimSpace(w.partial[:index])
		w.partial = w.partial[index+1:]
		if line != "" && w.emit != nil {
			w.emit(line)
		}
	}
	if len(w.partial) > 4096 {
		w.partial = w.partial[len(w.partial)-4096:]
	}
	return len(data), nil
}

func (w *activityWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text
}

func (u *desktopUI) activityReport() string {
	var report strings.Builder
	fmt.Fprintf(&report, "%s %s (%s/%s)\nExported %s\n", productName, app.Version, runtime.GOOS, runtime.GOARCH, time.Now().Format(time.RFC3339))
	if len(u.results) > 0 {
		report.WriteString("\n" + tr("Recent operations") + "\n")
		for _, event := range u.results {
			fields := nonEmpty(event.When.Local().Format(time.RFC3339), event.Plan, tr(event.Operation), tr(event.Outcome))
			report.WriteString(strings.Join(fields, " · ") + "\n")
			if event.Detail != "" {
				report.WriteString(event.Detail + "\n")
			}
		}
	}
	if u.sessionLog.Len() > 0 {
		report.WriteString("\n" + tr("Session log") + "\n")
		if u.sessionLogTrimmed {
			report.WriteString("[" + tr("Earlier session entries omitted") + "]\n")
		}
		report.Write(u.sessionLog.Bytes())
	}
	return strings.ToValidUTF8(report.String(), "\uFFFD")
}
