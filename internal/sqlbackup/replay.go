package sqlbackup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// Replay emits SQL only. The caller must isolate any actual import. All
// members are validated before the first byte is sent to the destination.
func Replay(ctx context.Context, dir string, until time.Time, out io.Writer) error {
	if !filepath.IsAbs(dir) {
		return errors.New("choose an absolute directory containing a restored archive")
	}
	manifest, info, err := regularFile(filepath.Join(dir, "replay.json"))
	if err != nil {
		return err
	}
	defer manifest.Close()
	if info.Size() > 4096 {
		return errors.New("oversize replay index")
	}
	var idx replayIndex
	raw, err := io.ReadAll(io.LimitReader(manifest, 4097))
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, &idx); err != nil || idx.Version != 1 || idx.Engine != "mariadb" && idx.Engine != "mysql" || !tableName.MatchString(idx.Database) || idx.First <= 0 || idx.Last < idx.First || idx.Last > 999999998 || idx.Last-idx.First >= 4096 {
		return errors.New("invalid PITR recovery set")
	}
	base, info, err := regularFile(filepath.Join(dir, "base.sql"))
	if err != nil {
		return err
	}
	defer base.Close()
	coords, err := baseline(base, info.Size(), idx.Engine, idx.Database)
	if err != nil {
		return err
	}
	if coords.Prefix != idx.Prefix || coords.Position != idx.Position || coords.First != idx.First {
		return errors.New("baseline does not match binary log coordinates")
	}
	tool := "mariadb-binlog"
	if idx.Engine == "mysql" {
		tool = "mysqlbinlog"
	}
	executable, err := trustedSQLExecutable(tool)
	if err != nil {
		return fmt.Errorf("install %s to replay this backup: %w", tool, err)
	}
	args := []string{"--no-defaults", "--verify-binlog-checksum", "--start-position=" + strconv.FormatInt(idx.Position, 10), "--database=" + idx.Database}
	if idx.Engine == "mysql" {
		args = append(args, "--skip-gtids")
	}
	if !until.IsZero() {
		if until.Nanosecond() != 0 {
			return errors.New("choose a whole second for --until")
		}
		args = append(args, "--stop-datetime="+until.UTC().Format("2006-01-02 15:04:05"))
	}
	var first, last uint32
	for n := idx.First; n <= idx.Last; n++ {
		path := filepath.Join(dir, idx.name(n))
		file, info, err := regularFile(path)
		if err != nil {
			return fmt.Errorf("binary log %s: %w", idx.name(n), err)
		}
		start, end, err := idx.inspect(ctx, file, info.Size(), n)
		file.Close()
		if err != nil {
			return fmt.Errorf("invalid log %s: %w", idx.name(n), err)
		}
		if n == idx.First {
			first = start
		}
		if end < last {
			return errors.New("binary log closing timestamps are not ordered")
		}
		last = end
		args = append(args, path)
	}
	if !until.IsZero() && (until.Unix() < int64(first) || until.Unix() > int64(last)) {
		return fmt.Errorf("requested time is outside the recorded range %s to %s", time.Unix(int64(first), 0).UTC().Format(time.RFC3339), time.Unix(int64(last), 0).UTC().Format(time.RFC3339))
	}
	if _, err := io.Copy(out, cancelReader{ctx, base}); err != nil {
		return err
	}
	if _, err := io.WriteString(out, "\nUSE `"+idx.Database+"`;\n"); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = []string{"TZ=UTC", "LC_ALL=C"}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	cmd.Stdout = out
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("binary log decoder failed: %w", err)
	}
	return ctx.Err()
}

type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancelReader) Read(b []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.r.Read(b)
}
