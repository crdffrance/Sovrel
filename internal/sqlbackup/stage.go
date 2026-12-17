package sqlbackup

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/crypto/chacha20poly1305"

	"sovrel.local/sovrel/internal/durable"
	"sovrel.local/sovrel/internal/privatefile"
	"sovrel.local/sovrel/internal/space"
)

const (
	stageBlock = 1 << 20
	stageMagic = "SOVSQL\x01"
)

type Stage struct {
	dir   *os.Root
	name  string
	aead  cipher.AEAD
	Ready bool
}

// NewStage opens the job's encrypted staging area. The caller must hold
// the repository lock for the entire lifecycle, including removal.
func NewStage(cacheDir, id string, key []byte) (*Stage, error) {
	if len(id) != 64 {
		return nil, errors.New("invalid SQL staging identity")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return nil, errors.New("invalid SQL staging identity")
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(cacheDir)
	if err != nil {
		return nil, err
	}
	return &Stage{dir: dir, name: "sql-" + id + ".pending", aead: aead}, nil
}

func (s *Stage) Close() error { return s.dir.Close() }

// Pending only detects the atomically published capture. Read authenticates it.
func (s *Stage) Pending() (bool, error) {
	_, err := s.dir.Lstat(s.name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Retire removes a published export from the resume queue before cleanup.
// The repository lock excludes concurrent captures. A crash or failed unlink
// leaves only disposable scratch data, never another pending transfer.
func (s *Stage) Retire() error {
	if err := s.dir.Rename(s.name, s.name+".tmp"); err != nil {
		return err
	}
	s.Ready = false
	return s.syncDir()
}

func (s *Stage) ClearTemporary() error {
	err := s.dir.Remove(s.name + ".tmp")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Stage) capture(
	ctx context.Context,
	captured time.Time,
	export func(io.Writer) error,
) error {
	return s.captureTo(ctx, captured, export, nil, nil)
}

func (s *Stage) captureTo(ctx context.Context, captured time.Time, export func(io.Writer) error, written chan<- struct{}, started func(*os.File) error) error {
	if err := space.Check(s.dir.Name(), stageBlock); err != nil {
		return err
	}
	temp := s.name + ".tmp"
	if err := s.ClearTemporary(); err != nil {
		return fmt.Errorf("clear temporary SQL staging file: %w", err)
	}
	f, err := s.dir.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create SQL staging file: %w", err)
	}
	defer s.dir.Remove(temp)
	defer f.Close()
	if err := privatefile.RestrictOpen(f, 0600); err != nil {
		return fmt.Errorf("protect SQL staging file: %w", err)
	}
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	defer encoder.Close()
	w := &stageWriter{
		ctx: ctx, stageRecords: stageRecords{aead: s.aead},
		dir: s.dir.Name(), written: written, out: f, encoder: encoder, buf: make([]byte, 0, stageBlock),
	}
	if _, err := rand.Read(w.nonce[:16]); err != nil {
		return err
	}
	if _, err := f.Write(append([]byte(stageMagic), w.nonce[:16]...)); err != nil {
		return err
	}
	date, err := captured.UTC().MarshalBinary()
	if err != nil {
		return err
	}
	if err := w.record(date); err != nil {
		return err
	}
	if started != nil {
		if err := started(f); err != nil {
			return err
		}
	}
	if err := export(w); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.bytes == 0 {
		return errors.New("database dump produced no SQL")
	}
	if err := w.flush(); err != nil {
		return err
	}
	// The authenticated empty record is written only after the client exits
	// successfully. Truncation at any earlier record fails on read.
	if err := w.record(nil); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := s.dir.Rename(temp, s.name); err != nil {
		return err
	}
	s.Ready = true
	return s.syncDir()
}

func (s *Stage) syncDir() error {
	dir, err := s.dir.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return durable.SyncDirectory(dir)
}

// Read authenticates the capture time and data before handing them to the
// engine. A caller must consume the entire capture before it may be committed.
func (s *Stage) Read(ctx context.Context, consume func(io.Reader, time.Time) error) error {
	info, err := s.dir.Lstat(s.name)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("no completed SQL export to resume")
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("SQL staging file is not a regular file")
	}
	f, err := s.dir.Open(s.name)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) {
		return errors.New("SQL staging file changed while opening")
	}
	if err := privatefile.CheckOpen(f, opened); err != nil {
		return err
	}
	return s.decode(ctx, f, consume, true)
}

func (s *Stage) decode(ctx context.Context, f io.Reader, consume func(io.Reader, time.Time) error, published bool) error {
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(stageBlock), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return err
	}
	defer decoder.Close()
	r := &stageReader{
		ctx: ctx, stageRecords: stageRecords{aead: s.aead},
		in: f, decoder: decoder, decoded: make([]byte, 0, stageBlock),
	}
	var magic [len(stageMagic)]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil || string(magic[:]) != stageMagic {
		return errors.New("invalid SQL staging header")
	}
	if _, err := io.ReadFull(f, r.nonce[:16]); err != nil {
		return errors.New("truncated SQL staging header")
	}
	date, err := r.record()
	if err != nil {
		return err
	}
	var captured time.Time
	if err := captured.UnmarshalBinary(date); err != nil || captured.IsZero() {
		return errors.New("invalid SQL capture time")
	}
	if published {
		s.Ready = true
	}
	if err := consume(r, captured.UTC()); err != nil {
		return err
	}
	if !r.finished {
		return errors.New("SQL staging file was not read to completion")
	}
	return nil
}

// A random 128-bit prefix distinguishes captures, and a 64-bit counter
// binds each authenticated record to its position within its capture.
type stageRecords struct {
	aead  cipher.AEAD
	nonce [chacha20poly1305.NonceSizeX]byte
}

func (s *stageRecords) advance() {
	seq := binary.BigEndian.Uint64(s.nonce[16:])
	binary.BigEndian.PutUint64(s.nonce[16:], seq+1)
}

type stageWriter struct {
	stageRecords
	ctx     context.Context
	dir     string
	out     io.Writer
	encoder *zstd.Encoder
	buf     []byte
	packed  []byte
	sealed  []byte
	bytes   int64
	written chan<- struct{}
}

func (w *stageWriter) Write(data []byte) (int, error) {
	n := 0
	for len(data) > 0 {
		if err := w.ctx.Err(); err != nil {
			return n, err
		}
		chunk := min(len(data), stageBlock-len(w.buf))
		w.buf = append(w.buf, data[:chunk]...)
		w.bytes += int64(chunk)
		n += chunk
		data = data[chunk:]
		if len(w.buf) == stageBlock {
			if err := w.flush(); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

func (w *stageWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	if err := space.Check(w.dir, uint64(len(w.buf))+128); err != nil {
		return err
	}
	w.packed = w.encoder.EncodeAll(w.buf, append(w.packed[:0], 1))
	payload := w.packed
	if len(w.packed) >= len(w.buf)+1 {
		payload = append(w.packed[:0], 0)
		payload = append(payload, w.buf...)
	}
	err := w.record(payload)
	w.buf = w.buf[:0]
	return err
}

func (w *stageWriter) record(data []byte) error {
	w.sealed = w.aead.Seal(w.sealed[:0], w.nonce[:], data, nil)
	w.advance()
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(w.sealed)))
	if _, err := w.out.Write(length[:]); err != nil {
		return err
	}
	_, err := w.out.Write(w.sealed)
	// Wake a reader at EOF once per complete record. Notifications coalesce
	// when the consumer is behind. A slow destination never stalls capture.
	if err == nil && w.written != nil {
		select {
		case w.written <- struct{}{}:
		default:
		}
	}
	return err
}

type stageReader struct {
	stageRecords
	ctx      context.Context
	in       io.Reader
	decoder  *zstd.Decoder
	sealed   []byte
	decoded  []byte
	rest     []byte
	finished bool
}

func (r *stageReader) record() ([]byte, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	var length [4]byte
	if _, err := io.ReadFull(r.in, length[:]); err != nil {
		return nil, fmt.Errorf("truncated encrypted SQL staging record: %w", io.ErrUnexpectedEOF)
	}
	size := int(binary.BigEndian.Uint32(length[:]))
	if size < r.aead.Overhead() || size > stageBlock+1+r.aead.Overhead() {
		return nil, errors.New("invalid encrypted SQL staging record size")
	}
	if cap(r.sealed) < size {
		r.sealed = make([]byte, size)
	} else {
		r.sealed = r.sealed[:size]
	}
	if _, err := io.ReadFull(r.in, r.sealed); err != nil {
		return nil, fmt.Errorf("read encrypted SQL staging record: %w", err)
	}
	opened, err := r.aead.Open(r.sealed[:0], r.nonce[:], r.sealed, nil)
	r.advance()
	if err != nil {
		return nil, fmt.Errorf("authenticate SQL staging record: %w", err)
	}
	return opened, nil
}

func (r *stageReader) Read(p []byte) (int, error) {
	if r.finished {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(r.rest) == 0 {
		record, err := r.record()
		if err != nil {
			return 0, err
		}
		if len(record) == 0 {
			var extra [1]byte
			if _, err := io.ReadFull(r.in, extra[:]); !errors.Is(err, io.EOF) {
				return 0, errors.New("unexpected data after SQL staging footer")
			}
			r.finished = true
			return 0, io.EOF
		}
		switch record[0] {
		case 0:
			r.rest = record[1:]
		case 1:
			r.decoded, err = r.decoder.DecodeAll(record[1:], r.decoded[:0])
			if err != nil {
				return 0, fmt.Errorf("decode SQL staging block: %w", err)
			}
			r.rest = r.decoded
		default:
			return 0, errors.New("invalid SQL staging compression flag")
		}
		if len(r.rest) == 0 {
			return 0, errors.New("empty SQL staging block")
		}
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}
