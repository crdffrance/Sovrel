package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/fleet"
)

// Discovery is advisory. Count visible server processes, including containers
// in the host PID namespace. Never send process names, paths, IDs or arguments.
// Zero means no evidence, not that a database is absent.
var sqlHint struct {
	sync.Mutex
	until time.Time
	count int
}

func localMySQLCount() int {
	if runtime.GOOS != "linux" {
		return 0
	}
	sqlHint.Lock()
	defer sqlHint.Unlock()
	if time.Now().After(sqlHint.until) {
		sqlHint.count = visibleMySQLCount("/proc")
		sqlHint.until = time.Now().Add(time.Minute)
	}
	return sqlHint.count
}
func visibleMySQLCount(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.ParseUint(entry.Name(), 10, 32); err != nil {
			continue
		}
		name, err := os.ReadFile(filepath.Join(dir, entry.Name(), "comm"))
		if err != nil {
			continue
		}
		switch strings.TrimSuffix(string(name), "\n") {
		case "mariadbd", "mysqld":
			n++
			if n == 1024 {
				return n
			}
		}
	}
	return n
}

// Older consoles use a closed schema. Keep the existing service hint.
func stripSQLCount(r *fleet.Report) bool {
	changed := false
	for _, p := range r.Plans {
		if l := p.Live; l != nil && l.Ops != nil && l.Ops.MySQLProcesses > 0 {
			l.Ops.MySQLProcesses = 0
			changed = true
		}
	}
	return changed
}
