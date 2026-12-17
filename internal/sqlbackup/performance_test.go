package sqlbackup

import (
	"bytes"
	"fmt"
	"io"
	"testing"
	"time"
)

// Mixed compressible SQL, not a single repeated row.
func sqlRows(n int) []byte {
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "INSERT INTO audit VALUES (%d,%d,'event-%x','user-%d','order shipped','2026-03-10 08:%02d:00');\n", i, i%19, i*98317, i%892, i%60)
	}
	return b.Bytes()[:n]
}
func TestCompressionBudgetChangesDuringCapture(t *testing.T) {
	s := testStage(t, t.TempDir())
	body := sqlRows(16*stageBlock + 13)
	var n, physical int
	s.CompressionWorkers = func() int {
		widths := []int{4, 1, 3, 2, 0, 9}
		v := widths[n%len(widths)]
		n++
		return v
	}
	s.Stored = func(k int) { physical += k }
	err := s.capture(t.Context(), time.Now(), func(w io.Writer) error {
		for i := 0; i < len(body); i += 10391 {
			if _, err := w.Write(body[i:min(i+10391, len(body))]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.dir.Stat(s.name)
	if err != nil || n < 6 || st.Size() != int64(physical) || physical >= len(body) {
		t.Fatal(n, physical, st, err)
	}
	if err = s.Read(t.Context(), func(r io.Reader, _ time.Time) error {
		got, err := io.ReadAll(r)
		if !bytes.Equal(got, body) {
			t.Error("wrong block order or missing data")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
func BenchmarkStageSQL(b *testing.B) {
	payload := sqlRows(32 * stageBlock)
	for _, width := range []int{1, 2, 4} {
		b.Run(fmt.Sprintf("width%d", width), func(b *testing.B) {
			s := testStage(b, b.TempDir())
			s.CompressionWorkers = func() int { return width }
			b.SetBytes(int64(len(payload)))
			b.ResetTimer()
			for b.Loop() {
				if err := s.capture(b.Context(), time.Now(), func(w io.Writer) error { _, e := w.Write(payload); return e }); err != nil {
					b.Fatal(err)
				}
			}
			st, err := s.dir.Stat(s.name)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(st.Size()), "bytes-on-disk")
		})
	}
}
