package sqlbackup

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// This models the output stream, not the database server or a real SQL import.
// Vary each block so lost, duplicated and reordered data are detectable.
func TestStageInterruptionPositions(t *testing.T) {
	for _, pct := range []int{10, 50, 90, 100} {
		t.Run(fmt.Sprint(pct), func(t *testing.T) {
			s := testStage(t, t.TempDir())
			s.CompressionWorkers = func() int { return 3 }
			interrupted := errors.New("source disconnected")
			err := s.capture(t.Context(), time.Now(), func(w io.Writer) error {
				block := make([]byte, stageBlock)
				for i := 0; i < pct/5; i++ {
					block[0] = byte(i)
					if _, err := w.Write(block); err != nil {
						return err
					}
				}
				// Even EOF with a non-zero dumper exit must not publish the file.
				return interrupted
			})
			if !errors.Is(err, interrupted) {
				t.Fatal(err)
			}
			if _, err := s.dir.Stat(s.name); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("incomplete export published: %v", err)
			}
		})
	}
}

func TestLargeSQLStream(t *testing.T) {
	if os.Getenv("SOVREL_LARGE_SQL") != "1" {
		t.Skip("opt in to a 70 GiB synthetic encrypted stage")
	}
	const count = 70 * 1024
	s := testStage(t, t.TempDir())
	s.CompressionWorkers = func() int { return 4 }
	payload := bytes.Repeat([]byte("INSERT INTO qa VALUES (1024, 'test row with repeated content');\n"), stageBlock/50)[:stageBlock]
	fill := func(i int) { copy(payload, fmt.Sprintf("-- table %06d block %06d\n", max(0, i-count*9/10), i)) }
	start := time.Now()
	err := s.capture(t.Context(), start, func(w io.Writer) error {
		for i := 0; i < count; i++ {
			fill(i)
			if _, err := w.Write(payload); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.dir.Stat(s.name)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("capture=%s bytes=%d stored=%d", time.Since(start), int64(count)*stageBlock, st.Size())
	start = time.Now()
	err = s.Read(t.Context(), func(r io.Reader, _ time.Time) error {
		buf := make([]byte, stageBlock)
		for i := 0; i < count; i++ {
			fill(i)
			if _, err := io.ReadFull(r, buf); err != nil {
				return err
			}
			if !bytes.Equal(buf, payload) {
				return fmt.Errorf("mismatch at block %d", i)
			}
		}
		if n, err := r.Read(buf); n != 0 || err != io.EOF {
			return fmt.Errorf("unexpected end: %d %v", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("authenticated read and byte comparison=%s", time.Since(start))
}

// Separate the compression level from the number of encoder workers.
// Measure the worst-case fallback to raw records for incompressible input.
func BenchmarkStageCompression(b *testing.B) {
	sql := sqlRows(stageBlock)
	random := make([]byte, stageBlock)
	if _, err := rand.Read(random); err != nil {
		b.Fatal(err)
	}
	for _, sample := range []struct {
		name string
		data []byte
	}{{"sql", sql}, {"binary", random}} {
		for _, level := range []zstd.EncoderLevel{zstd.SpeedFastest, zstd.SpeedDefault, zstd.SpeedBetterCompression} {
			b.Run(sample.name+"/"+level.String(), func(b *testing.B) {
				enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(level), zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(stageBlock))
				if err != nil {
					b.Fatal(err)
				}
				defer enc.Close()
				var out []byte
				b.SetBytes(stageBlock)
				for b.Loop() {
					out = enc.EncodeAll(sample.data, out[:0])
				}
				dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(stageBlock))
				if err != nil {
					b.Fatal(err)
				}
				defer dec.Close()
				got, err := dec.DecodeAll(out, nil)
				if err != nil || !bytes.Equal(got, sample.data) {
					b.Fatalf("invalid round trip: %v", err)
				}
				b.ReportMetric(float64(min(len(out), stageBlock)), "payload-B")
			})
		}
	}
}
