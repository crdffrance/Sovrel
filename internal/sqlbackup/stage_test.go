package sqlbackup

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testStage(t *testing.T, dir string) *Stage {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	s, err := NewStage(dir, strings.Repeat("a", 64), key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSQLStageRoundTripAndTamperDetection(t *testing.T) {
	dir := t.TempDir()
	stage := testStage(t, dir)
	body := append(bytes.Repeat([]byte("INSERT INTO qa VALUES ('private row');\n"), 40000), make([]byte, stageBlock)...)
	if _, err := rand.Read(body[len(body)-stageBlock:]); err != nil {
		t.Fatal(err)
	}
	captured := time.Date(2026, 12, 12, 11, 0, 0, 123, time.UTC)
	if err := stage.capture(t.Context(), captured, func(out io.Writer) error {
		_, err := out.Write(body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	consume := func(r io.Reader, date time.Time) error {
		if !date.Equal(captured) {
			t.Errorf("capture date = %s, want %s", date, captured)
		}
		got, err := io.ReadAll(r)
		if err == nil && !bytes.Equal(got, body) {
			t.Error("round trip changed the dump")
		}
		return err
	}
	if err := stage.Read(t.Context(), consume); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stage.name)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(saved, []byte("private row")) || len(saved) >= len(body) {
		t.Fatal("expected compressed, encrypted staging file")
	}
	corrupted := bytes.Clone(saved)
	corrupted[len(corrupted)/2] ^= 1
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"truncated", saved[:len(saved)-20]},
		{"modified", corrupted},
		{"trailing data", append(bytes.Clone(saved), 'x')},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, test.data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := stage.Read(t.Context(), consume); err == nil {
				t.Fatal("stage accepted a corrupt export")
			}
		})
	}
}

func TestFailedOrCancelledCaptureCannotReplaceCompletedStage(t *testing.T) {
	dir := t.TempDir()
	stage := testStage(t, dir)
	failed := errors.New("client exited unsuccessfully")
	capture := func(ctx context.Context, data string, result error) error {
		return stage.capture(ctx, time.Now(), func(out io.Writer) error {
			if _, err := io.WriteString(out, data); err != nil {
				return err
			}
			return result
		})
	}
	if err := capture(t.Context(), "partial", failed); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if stage.Ready {
		t.Fatal("failed export reported ready")
	}
	if err := capture(t.Context(), "complete", nil); err != nil {
		t.Fatal(err)
	}
	if err := capture(t.Context(), "partial", failed); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := capture(ctx, "another partial capture", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := stage.Read(t.Context(), func(r io.Reader, _ time.Time) error {
		got, err := io.ReadAll(r)
		if string(got) != "complete" {
			t.Errorf("restored %q after failed replacement", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, stage.name+".tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial temporary export remains: %v", err)
	}
}

func TestPublishedSQLStageCannotResumeAfterInterruptedCleanup(t *testing.T) {
	dir := t.TempDir()
	stage := testStage(t, dir)
	capture := func(sql string) {
		t.Helper()
		if err := stage.capture(t.Context(), time.Now(), func(out io.Writer) error {
			_, err := io.WriteString(out, sql)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	capture("SELECT 1;")
	if err := stage.Retire(); err != nil {
		t.Fatal(err)
	}
	// Deliberately skip ClearTemporary as if the agent stopped after retirement.
	if _, err := os.Stat(filepath.Join(dir, stage.name+".tmp")); err != nil {
		t.Fatal(err)
	}
	if pending, err := stage.Pending(); pending || err != nil {
		t.Fatalf("published export is pending: %v %v", pending, err)
	}
	capture("SELECT 2;")
	if err := stage.Read(t.Context(), func(in io.Reader, _ time.Time) error {
		got, err := io.ReadAll(in)
		if string(got) != "SELECT 2;" {
			t.Fatalf("replayed old data: %q", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
