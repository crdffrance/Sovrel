package engine

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func compressionSamples() map[string][]byte {
	var logs, sql strings.Builder
	random := rand.New(rand.NewPCG(1234, 5678))
	services := []string{"archive", "database", "network", "scheduler", "desktop"}
	for i := range 12_000 {
		service := services[random.IntN(len(services))]
		fmt.Fprintf(&logs, "2026-12-11T%02d:%02d:%02dZ INFO %s request=%08x status=%d latency_us=%d\n",
			i/3600, i/60%60, i%60, service, random.Uint32(), 200+random.IntN(10), 50+random.IntN(10_000))
		fmt.Fprintf(&sql, "INSERT INTO jobs (id, name, created_at, total, state) VALUES (%d,'%s-%04d','2026-12-11',%d,'complete');\n",
			i, service, random.IntN(2000), random.IntN(100_000_000))
	}
	var encoded bytes.Buffer
	zip := gzip.NewWriter(&encoded)
	_, _ = zip.Write([]byte(logs.String()))
	_, _ = zip.Write([]byte(sql.String()))
	_ = zip.Close()
	return map[string][]byte{"logs": []byte(logs.String()), "sql": []byte(sql.String()), "gzip": encoded.Bytes()}
}

func TestRawFrameEncoding(t *testing.T) {
	plain := []byte("sovrel")
	legacyFrame := []byte("\x00\x00\x00\x00\x06sovrel")
	encoded, saved, err := frame(plain, "off")
	if err != nil || saved != 0 || !bytes.Equal(encoded, legacyFrame) {
		t.Fatalf("raw frame changed: %x, saved %d, error %v", encoded, saved, err)
	}
	decoded, err := unframe(legacyFrame, len(plain))
	if err != nil || !bytes.Equal(decoded, plain) {
		t.Fatalf("previous raw frame: %q, error %v", decoded, err)
	}
}

func TestCompressionProfilesRoundTrip(t *testing.T) {
	for name, input := range compressionSamples() {
		t.Run(name, func(t *testing.T) {
			for _, profile := range []string{"auto", "balanced", "off"} {
				encoded, _, err := frame(input, profile)
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := unframe(encoded, len(input))
				if err != nil || !bytes.Equal(decoded, input) {
					t.Fatalf("%s round trip: %v", profile, err)
				}
				if profile == "off" && encoded[0] != 0 || len(encoded) > len(input)+5 {
					t.Fatalf("%s selected the wrong representation", profile)
				}
			}
		})
	}
}

func BenchmarkCompressionProfiles(b *testing.B) {
	for name, input := range compressionSamples() {
		b.Run(name, func(b *testing.B) {
			for _, profile := range []string{"auto", "balanced", "off"} {
				b.Run(profile, func(b *testing.B) {
					b.SetBytes(int64(len(input)))
					encoded, _, err := frame(input, profile)
					if err != nil {
						b.Fatal(err)
					}
					b.ResetTimer()
					for b.Loop() {
						if _, _, err := frame(input, profile); err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(100*float64(len(encoded)-5)/float64(len(input)), "stored-%")
				})
			}
		})
	}
}

func TestMediaProbeChecksContent(t *testing.T) {
	samples := compressionSamples()
	if !compressedMedia(samples["gzip"]) {
		t.Fatal("gzip fixture unnecessarily recompressed")
	}
	plain := append([]byte{0x1f, 0x8b, 8, 0}, samples["logs"]...)
	if compressedMedia(plain) {
		t.Fatal("misleading prefix")
	}
	data, saved, err := frame(plain, "auto")
	if err != nil || saved <= 0 {
		t.Fatal(err, saved)
	}
	got, err := unframe(data, len(plain))
	if err != nil || !bytes.Equal(plain, got) {
		t.Fatal("changed content", err)
	}
}

func TestArchiveProbeUsesContents(t *testing.T) {
	samples := compressionSamples()
	for _, sig := range []string{"7z\xbc\xaf", "Rar!", "BZh9", "\x04\x22\x4d\x18", "PK\x07\x08"} {
		if !compressedMedia(append([]byte(sig), samples["gzip"]...)) {
			t.Fatalf("missed %q", sig)
		}
		if compressedMedia(append([]byte(sig), samples["logs"]...)) {
			t.Fatalf("trusted header %q", sig)
		}
	}
}
