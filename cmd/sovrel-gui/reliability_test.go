package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
	"sovrel.local/sovrel/internal/app"
)

func TestEveryDesktopMessage(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil || len(paths) == 0 {
		t.Fatal("missing desktop sources", err)
	}
	keys := map[string]bool{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			name, ok := call.Fun.(*ast.Ident)
			if !ok || name.Name != "tr" {
				return true
			}
			literal, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				return true
			}
			key, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Error(err)
			}
			keys[key] = true
			return true
		})
	}
	if len(keys) < 300 {
		t.Fatal("unexpected message count", len(keys))
	}
	format := regexp.MustCompile(`%[+.0-9]*[dfqsv]`)
	for _, locale := range desktopLanguages[1:] {
		catalog, err := loadDesktopMessages(locale.code)
		if err != nil {
			t.Fatal(err)
		}
		for key := range keys {
			if strings.TrimSpace(catalog[key]) == "" {
				t.Errorf("%s missing %q", locale.code, key)
			}
		}
		for _, action := range []string{"Add folder", "Omitted files", "Remove plan", "Stop background agent"} {
			if catalog[action+"…"] != catalog[action]+"…" {
				t.Errorf("%s inconsistent dialogue label for %q", locale.code, action)
			}
		}
		if catalog[trayBackupAttentionText] != catalog[trayBackupText]+" · "+catalog["Needs attention"] {
			t.Errorf("%s tray does not use the same alert as the plan", locale.code)
		}
		for key, value := range catalog {
			for _, literal := range []string{"Apache-2.0", "private.json", "fingerprint.txt", "sovrel agent secure", "sovrel agent enable --user root", "[sovrel]"} {
				if strings.Count(key, literal) != strings.Count(value, literal) {
					t.Errorf("%s changed literal %q in %q", locale.code, literal, key)
				}
			}
			if !slices.Equal(format.FindAllString(key, -1), format.FindAllString(value, -1)) {
				t.Errorf("%s wrong placeholders %q -> %q", locale.code, key, value)
			}
		}
		for key, n := range map[string]int{"Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec": 12, "Mo Tu We Th Fr Sa Su": 7} {
			names := strings.Fields(catalog[key])
			if len(names) != n {
				t.Errorf("%s malformed calendar labels %v", locale.code, names)
			}
		}
	}
}

func TestOverviewCountsAndCalendar(t *testing.T) {
	if dayImportance(app.DaySummary{Points: 3, Partial: 1, Informational: 1}) != widget.HighImportance ||
		dayImportance(app.DaySummary{Points: 3, Partial: 2, Informational: 1}) != widget.WarningImportance ||
		dayImportance(app.DaySummary{Points: 3, Partial: 1, Informational: 1, Failed: 1}) != widget.DangerImportance {
		t.Fatal("wrong severity for informational or mixed days")
	}
	now := time.Now()
	state := app.DesktopPlanState{LastComplete: now.Add(-time.Hour), BackupInterval: "6h", AgentRunning: true}
	rows := []protectionRow{{state: state}, {state: state}, {state: state}, {state: state}, {err: os.ErrPermission}}
	rows[1].state.LastPartial = now
	rows[2].state.AgentRunning = false
	rows[3].state.PauseUntil = now.Add(time.Hour)
	a, b, c := protectionCounts(rows, now)
	if a != 1 || b != 1 || c != 3 {
		t.Fatal(a, b, c)
	}
	if dayImportance(app.DaySummary{Points: 3, Failed: 1}) != widget.DangerImportance || dayImportance(app.DaySummary{Points: 1, Partial: 1}) != widget.WarningImportance {
		t.Fatal("hidden backup problem")
	}
	u := testDesktop(t)
	for _, n := range []int{7, 30, 90} {
		cal := protectionCalendar([]app.DaySummary{{Date: now.Format(time.DateOnly), Points: 3, Partial: 1}}, now, n)
		if cal.MinSize().Height == 0 {
			t.Fatal(fmt.Sprint("empty calendar ", n))
		}
	}
	u.recoveryChecks(app.Plan{}, app.Insights{UsesPhrase: true})
	if u.window.Canvas().Overlays().Top() == nil {
		t.Fatal("missing recovery options")
	}
}

func TestMigrationStartsFreshAndEstimateIsCancelable(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("SOVREL_CONFIG", config)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "récupéré.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	u := testDesktop(t)
	u.dispatch(func() {
		u.protectRestoredFolder(dir)
		w := u.wizard
		if w == nil || w.replacement || w.automatic.Checked || scheduleValue(w.prune.Text) != "off" || w.phrase.Text != "" || !slices.Equal(w.sources, []string{dir}) {
			t.Error("unsafe migration defaults")
			return
		}
		w.estimate()
		w.cancelEstimate()
		w.estimate()
	})
	waitDesktop(t, u, func() bool { return u.wizard != nil && u.wizard.stopEstimate == nil })
	u.dispatch(func() {
		if !strings.Contains(u.wizard.estimateText.Text, "1 file") {
			t.Error(u.wizard.estimateText.Text)
		}
		u.wizard.dialog.Hide()
	})
	if _, e := os.Lstat(config); !os.IsNotExist(e) {
		t.Fatal("migration saved without confirmation", e)
	}
}

func TestFileServiceWaitsForUnlock(t *testing.T) {
	u := testDesktop(t)
	u.privacy.locked = true
	path := filepath.Join(t.TempDir(), "example.txt")
	u.fileRequest(path)
	if u.pendingSource != path || u.window.Canvas().Overlays().Top() != nil {
		t.Fatal("request displayed before unlock")
	}
}

func TestCaptureForm(t *testing.T) {
	u := testDesktop(t)
	form := u.systemBackups(Overview{}).(*fyne.Container)
	job := form.Objects[1].(*widget.Form).Items[0].Widget.(*widget.Entry)
	kind := form.Objects[2].(*widget.Select)
	source := form.Objects[4].(*fyne.Container)
	if source.Visible() || kind.Selected != captureLabel("inventory") {
		t.Fatal("inventory must not require a disk path")
	}
	job.SetText("machine")
	kind.SetSelectedIndex(1)
	if !source.Visible() {
		t.Fatal("missing offline disk selector")
	}
	var text *widget.Entry
	for _, o := range source.Objects {
		if e, ok := o.(*widget.Entry); ok {
			text = e
		}
	}
	if text == nil {
		t.Fatal("missing source field")
	}
	text.SetText("test.img")
	kind.SetSelectedIndex(0)
	if source.Visible() || text.Text != "" {
		t.Fatal("previous disk selection leaked into another capture")
	}
}
