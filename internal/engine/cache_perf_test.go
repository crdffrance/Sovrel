package engine

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Exercise both B-trees on disk without ever opening the user's cache.
// BLOB is an experiment only: the production schema remains unchanged.
func BenchmarkCacheKeyBatch(b *testing.B) {
	const rows = 32768
	for _, affinity := range []string{"TEXT", "BLOB"} {
		for _, width := range []int{128, 256, 512} {
			b.Run(fmt.Sprintf("%s/%d", affinity, width), func(b *testing.B) {
				keys := make([]any, rows+1)
				for i := range keys {
					sum := sha256.Sum256([]byte(fmt.Sprint(i)))
					if affinity == "TEXT" {
						keys[i] = hex.EncodeToString(sum[:])
					} else {
						keys[i] = sum[:]
					}
				}
				dir := b.TempDir()
				b.ResetTimer()
				for round := 0; round < b.N; round++ {
					b.StopTimer()
					name := filepath.Join(dir, "cache")
					db, err := sql.Open("sqlite", name)
					check := func(e error) {
						b.Helper()
						if e != nil {
							b.Fatal(e)
						}
					}
					check(err)
					_, err = db.Exec(fmt.Sprintf("CREATE TABLE chunks(id %[1]s NOT NULL, pack %[1]s NOT NULL, PRIMARY KEY(id,pack)) WITHOUT ROWID; CREATE INDEX chunk_pack ON chunks(pack)", affinity))
					check(err)
					args := make([]any, width+1)
					args[0] = keys[0]
					b.StartTimer()
					tx, err := db.Begin()
					check(err)
					stmt, err := tx.Prepare(chunkInsert(width))
					check(err)
					for start := 1; start <= rows; start += width {
						copy(args[1:], keys[start:start+width])
						_, err = stmt.Exec(args...)
						check(err)
					}
					check(stmt.Close())
					check(tx.Commit())
					b.StopTimer()
					var n int
					check(db.QueryRow("SELECT count(*) FROM chunks WHERE pack=?", keys[0]).Scan(&n))
					if n != rows {
						b.Fatal(n)
					}
					check(db.Close())
					st, err := os.Stat(name)
					check(err)
					b.ReportMetric(float64(st.Size())/rows, "disk-B/key")
					check(os.Remove(name))
				}
			})
		}
	}
}
