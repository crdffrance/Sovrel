package app

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestTerminalHelpPreservesText(t *testing.T) {
	plain := "sovrel " + Version + usage
	colored := terminalColors(true).help()
	if !strings.Contains(colored, cyan+"backup"+resetStyle) ||
		strings.NewReplacer(cyan, "", resetStyle, "").Replace(colored) != plain ||
		terminalColors(false).help() != plain {
		t.Fatalf("unexpected help: %q", colored)
	}
}

func TestTerminalLogStylesAndRedaction(t *testing.T) {
	var output bytes.Buffer
	l := newRunLog(&output)
	l.colors, l.debug = true, true
	l.secrets = []string{"secret"}
	l.info("ready")
	l.success("saved")
	l.warn("partial")
	l.errorf("failed")
	l.debugf("secret\x1b[31m\r")
	lines := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n")
	want := []struct{ style, level, text string }{
		{cyan, "INFO", "ready"},
		{green, "INFO", "saved"},
		{yellow, "WARN", "partial"},
		{red, "ERRO", "failed"},
		{magenta, "DEBU", "[REDACTED]\\x1b[31m\\r"},
	}
	if len(lines) != len(want) {
		t.Fatal(output.String())
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w.style+w.level+"[") || !strings.HasSuffix(lines[i], "]"+resetStyle+" "+w.text) {
			t.Errorf("log line %d: %q", i, lines[i])
		}
	}
}

func TestTerminalBackupProgressColors(t *testing.T) {
	for _, test := range []struct {
		stats model.Stats
		style string
	}{
		{model.Stats{}, green},
		{model.Stats{SkippedLockedFiles: 1}, yellow},
		{model.Stats{SkippedSourceEntries: 1}, yellow},
	} {
		var output bytes.Buffer
		p := newBackupProgress(&output, "test", 2, 1024)
		p.terminal, p.colors = true, true
		p.update(model.Stats{ProcessedBytes: 512, CurrentPath: "résumé\x1b[2J\n"})
		p.finish(true, test.stats)
		got := output.String()
		if !strings.Contains(got, cyan+"[") || !strings.Contains(got, "50%"+resetStyle) ||
			!strings.Contains(got, "résumé?[2J?") || !strings.Contains(got, test.style+"[==================] 100%"+resetStyle) {
			t.Errorf("unexpected progress: %q", got)
		}
	}
}

func TestRedirectedLogGetsNoTerminalCodes(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	newRunLog(f).success("saved")
	newBackupProgress(f, "test", 1, 100).finish(true, model.Stats{Files: 1, ProcessedBytes: 100})
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile("^INFO\\[[0-9]+\\] saved\nBackup test: 100% ").Match(data) || bytes.ContainsRune(data, '\x1b') {
		t.Errorf("unexpected redirected log: %q", data)
	}
}
