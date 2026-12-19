package sqlbackup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestArchiveChain(t *testing.T) {
	dir := t.TempDir()
	db := model.Database{Engine: "mariadb", Name: "billing", PITRBase: filepath.Join(dir, "dump.sql"), BinlogDir: dir}
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("dump.sql", []byte("-- CHANGE MASTER TO MASTER_LOG_FILE='qa.000001', MASTER_LOG_POS=27;\nUSE `billing`;\n-- Dump completed on test\n"))
	logFile := func(next string, server uint32, group bool) []byte {
		b := []byte("\xfebin")
		le := binary.LittleEndian
		event := func(kind byte, data []byte, zero bool) {
			h := make([]byte, 19)
			le.PutUint32(h, 12345)
			h[4] = kind
			le.PutUint32(h[5:], server)
			le.PutUint32(h[9:], uint32(23+len(data)))
			if !zero {
				le.PutUint32(h[13:], uint32(len(b)+23+len(data)))
			}
			e := append(h, data...)
			b = append(b, le.AppendUint32(e, crc32.ChecksumIEEE(e))...)
		}
		event(15, nil, false)
		event(19, make([]byte, 190000), group)
		event(4, append(le.AppendUint64(nil, 4), next...), false)
		return b
	}
	ctx := context.Background()
	fail := func() {
		t.Helper()
		if _, _, err := PlanArchive(ctx, db); err == nil {
			t.Fatal("invalid chain accepted")
		}
	}
	one := logFile("qa.000002", 7, true)
	write("qa.000001", one)
	fail()
	write("qa.000003", []byte("not closed yet"))
	fail()
	write("qa.000002", logFile("qa.000003", 9, false))
	fail()
	write("qa.000002", logFile("qa.000004", 7, false))
	fail()
	write("qa.000002", logFile("qa.000003", 7, false))
	older := logFile("qa.000003", 7, false)
	offset := len(older) - 31 - len("qa.000003")
	binary.LittleEndian.PutUint32(older[offset:], 12344)
	binary.LittleEndian.PutUint32(older[len(older)-4:], crc32.ChecksumIEEE(older[offset:len(older)-4]))
	write("qa.000002", older)
	fail()
	write("qa.000002", logFile("qa.000003", 7, false))
	members, idx, err := PlanArchive(ctx, db)
	if err != nil || len(members) != 3 {
		t.Fatalf("chain: %v %d", err, len(members))
	}
	if end, e := ArchiveCutoff(idx); e != nil || end.Unix() != 12345 {
		t.Fatal(end, e)
	}
	for _, m := range members {
		data, e := os.ReadFile(m.Path)
		if e != nil {
			t.Fatal(e)
		}
		if e = m.Validate(ctx, bytes.NewReader(data)); e != nil {
			t.Fatal(e)
		}
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := PlanArchive(cancelCtx, db); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := members[1].Validate(cancelCtx, bytes.NewReader(one)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	one[800] ^= 1
	if members[1].Validate(ctx, bytes.NewReader(one)) == nil {
		t.Fatal("damaged body accepted")
	}
	one[800] ^= 1
	db.Engine = "mysql"
	mysql, _, err := PlanArchive(ctx, db)
	if err != nil || mysql[1].Scope == members[1].Scope || mysql[1].Validate(ctx, bytes.NewReader(one)) == nil {
		t.Fatal("MySQL zero event position", err)
	}
	db.Engine = "mariadb"
	write("dump.sql", []byte("-- CHANGE MASTER TO MASTER_LOG_FILE='qa.000001', MASTER_LOG_POS=28;\nUSE `billing`;\n-- Dump completed on test\n"))
	wrong, _, err := PlanArchive(ctx, db)
	if err != nil || wrong[1].Validate(ctx, bytes.NewReader(one)) == nil {
		t.Fatal("unaligned coordinate", err)
	}
	db.Consistency = model.SQLLocked
	fail()
	db.Consistency = ""
	db.Name = "other"
	fail()
}
