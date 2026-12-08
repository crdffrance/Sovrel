//go:build darwin || windows

package main

import (
	"strings"
	"sync"
)

const maxActivityText = 128 << 10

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
