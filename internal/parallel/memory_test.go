package parallel

import (
	"strings"
	"testing"
)

func TestCleanFileAllowance(t *testing.T) {
	const base = "inactive_file 800\nfile 900\nshmem 50\nfile_dirty 10\nfile_writeback 20\nfile_mapped 20\nanon 1\n"
	if n := cleanFileAllowance([]byte(base), 950, 1200); n != 350 {
		t.Fatalf("got %d", n)
	}
	if n := cleanFileAllowance([]byte(base), 950, 960); n != 320 {
		t.Fatalf("limit: %d", n)
	}
	for _, bad := range []string{"", base + "file 90\n", strings.Replace(base, "file 900", "file 50", 1), strings.Replace(base, "file 900", "file 990", 1), strings.Replace(base, "shmem", "other", 1), strings.Replace(base, "50", "-1", 1), strings.Replace(base, "50", "760", 1)} {
		if cleanFileAllowance([]byte(bad), 950, 1200) != 0 {
			t.Fatalf("accepted %q", bad)
		}
	}
	if cleanFileAllowance([]byte(base), 970, 960) != 0 {
		t.Fatal("over limit")
	}
}
