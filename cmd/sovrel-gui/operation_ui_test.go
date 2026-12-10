package main

import (
	"fmt"
	"net"
	"os"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/model"
)

func TestActionFailureHintDistinguishesSourceLocks(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"locked source", fmt.Errorf("scan files: %w", engine.ErrSourceFileLocked), "locked a source file"},
		{"unsupported source type", fmt.Errorf("scan files: %w", engine.ErrUnsupportedSourceType), "unsupported file type"},
		{"source permissions", &os.PathError{Op: "read", Path: "test.txt", Err: os.ErrPermission}, "Access was denied"},
		{"network failure", &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}, "destination could not be reached"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if hint := actionFailureHint("Backup", test.err); !strings.Contains(hint, test.want) {
				t.Fatalf("hint %q does not contain %q", hint, test.want)
			}
		})
	}
}

func TestPartialRestoreShowsOmittedFiles(t *testing.T) {
	u := testDesktop(t)
	r := u.restore
	if !r.omittedFiles.Hidden {
		t.Fatal("an empty restore view should not show omissions")
	}
	r.selected = model.Snapshot{ID: "partial", SkippedLockedFiles: 1, SkippedLockedPaths: []string{"documents/in-use.txt"}}
	r.updateButtons()
	if r.omittedFiles.Hidden || !strings.Contains(r.snapshotText(r.selected), "Partial (1 locked file omitted)") {
		t.Fatal("partial restore point is not clearly marked")
	}
	test.Tap(r.omittedFiles)
	if button := journeyDialogButton(u.window.Canvas(), "Done"); button == nil {
		t.Fatal("omitted files dialog did not open")
	} else {
		test.Tap(button)
	}
	r.clearHistory()
	if !r.omittedFiles.Hidden {
		t.Fatal("clearing the restore points retained the previous omissions")
	}
}
