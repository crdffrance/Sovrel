package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"sovrel.local/sovrel/internal/model"
)

func TestChangedFilesEndOfRoot(t *testing.T) {
	f := setup(t)
	const folder = "folder"
	const a = "a-🚀.txt"
	const b = "b.txt"
	root := filepath.Join(f.source, folder)
	for _, file := range []string{a, b, "z.txt", "hidden.tmp"} {
		write(t, filepath.Join(root, file), []byte("old"))
	}
	f.job.Roots[0].Include = []string{"folder/*.txt"}
	f.opt.StreamManifest = true
	var retried bool
	var warnings []string
	f.opt.Warning = func(s string) { warnings = append(warnings, s) }
	f.opt.Info = func(s string) {
		if strings.HasPrefix(s, "Retrying") {
			retried = true
		}
	}
	seen := map[string]bool{}
	f.opt.Progress = func(st model.Stats) {
		if seen[st.CurrentPath] || st.CurrentPath == "" {
			return
		}
		seen[st.CurrentPath] = true
		if retried {
			t.Fatal("retried before finishing scan")
		}
		switch st.CurrentPath {
		case "root/folder/" + a:
			write(t, filepath.Join(root, a), []byte("intermediate"))
		case "root/folder/" + b:
			if err := os.Remove(filepath.Join(root, b)); err != nil {
				t.Fatal(err)
			}
		case "root/folder/z.txt":
			write(t, filepath.Join(root, a), []byte("final"))
			write(t, filepath.Join(root, b), []byte("reappeared"))
		}
	}
	point, stats := f.backup(t)
	if !retried || stats.Files != 3 || stats.ProcessedBytes != 18 || point.OmittedEntries() != 0 || len(warnings) > 0 {
		t.Fatalf("retry summary %+v %v", stats, warnings)
	}
	snap, err := ReadSnapshot(t.Context(), f.store, f.vault, point.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"root/folder/" + a: "final", "root/folder/" + b: "reappeared", "root/folder/z.txt": "old"}
	for _, entry := range snap.Entries {
		if entry.Kind != "file" {
			continue
		}
		val, ok := want[entry.Path]
		if !ok || entry.Size != int64(len(val)) || !slices.Equal(entry.Chunks, []string{f.vault.ID("chunk", []byte(val))}) {
			t.Fatalf("wrong or duplicate entry: %+v", entry)
		}
		delete(want, entry.Path)
	}
	if len(want) != 0 {
		t.Fatal(want)
	}
}

func TestChangedFileKeepsChanging(t *testing.T) {
	f := setup(t)
	file := filepath.Join(f.source, "active")
	write(t, file, []byte("a"))
	write(t, filepath.Join(f.source, "stable"), []byte("safe"))
	count := 0
	f.opt.Progress = func(st model.Stats) {
		// The final progress notification also carries the last filename.
		if st.CurrentPath == "root/active" && st.SkippedSourceEntries == 0 {
			count++
			write(t, file, []byte(strings.Repeat("x", count+1)))
		}
	}
	point, stats := f.backup(t)
	if count != 2 || stats.TransientOmissions != 0 || stats.Files != 1 || stats.ProcessedBytes != 4 || stats.SkippedSourceEntries != 1 || point.OmittedEntries() != 1 || !slices.Equal(point.SkippedSourcePaths, []string{"root/active"}) {
		t.Fatalf("expected one omission after two attempts: %d %+v %+v", count, stats, point)
	}
	if slices.ContainsFunc(point.Entries, func(e model.Entry) bool { return e.Path == "root/active" }) {
		t.Fatal("published unstable file")
	}
}

func TestChangedFileRetryRejectsReplacements(t *testing.T) {
	for _, kind := range []string{"protected", "file-link", "parent-link", "directory"} {
		t.Run(kind, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.HasSuffix(kind, "link") {
				// Windows can create links with the required privilege or
				// Developer Mode. Probe only inside a disposable test directory.
				dir := t.TempDir()
				if err := os.Symlink(dir, filepath.Join(t.TempDir(), "probe")); err != nil {
					t.Skipf("symlink creation unavailable: %v", err)
				}
			}
			f := setup(t)
			folder := filepath.Join(f.source, "selected")
			item := filepath.Join(folder, "file")
			secret := filepath.Join(f.source, "excluded", "file")
			write(t, secret, []byte("private"))
			write(t, item, []byte("before"))
			f.job.Roots[0].Exclude = []string{"excluded"}
			f.opt.ExcludePaths = append(f.opt.ExcludePaths, secret)
			changed := false
			f.opt.Progress = func(st model.Stats) {
				if st.CurrentPath == "root/selected/file" && !changed {
					changed = true
					write(t, item, []byte("updated"))
				}
			}
			f.opt.Info = func(s string) {
				if !strings.HasPrefix(s, "Retrying") {
					return
				}
				if err := os.Remove(item); err != nil {
					t.Fatal(err)
				}
				var err error
				switch kind {
				case "protected":
					err = os.Link(secret, item)
				case "file-link":
					err = os.Symlink("../excluded/file", item)
				case "parent-link":
					if err = os.Remove(folder); err == nil {
						err = os.Symlink("excluded", folder)
					}
				case "directory":
					err = os.Mkdir(item, 0700)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			point, stats := f.backup(t)
			if !changed || stats.Files != 0 || point.OmittedEntries() != 1 || stats.ReadBytes != 0 {
				t.Fatalf("replacement accepted: %+v", stats)
			}
		})
	}
}

func TestChangedFileRetryCancellationAndErrors(t *testing.T) {
	for _, cancelRun := range []bool{false, true} {
		f := setup(t)
		file := filepath.Join(f.source, "item")
		write(t, file, []byte("old"))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := true
		f.opt.Progress = func(st model.Stats) {
			if first && st.CurrentPath == "root/item" {
				first = false
				write(t, file, []byte("replacement"))
			}
		}
		f.opt.Info = func(s string) {
			if cancelRun && strings.HasPrefix(s, "Retrying") {
				cancel()
			}
		}
		f.opt.PaceSource = func(context.Context, int) error { return fs.ErrNotExist }
		_, _, err := Backup(ctx, f.store, f.vault, f.opt, f.job)
		want := fs.ErrNotExist
		if cancelRun {
			want = context.Canceled
		}
		if !errors.Is(err, want) {
			t.Fatalf("expected %v, got %v", want, err)
		}
		if list, err := ListSnapshots(t.Context(), f.store, f.vault); err != nil || len(list) > 0 {
			t.Fatalf("failure published a snapshot: %v %v", list, err)
		}
	}
}

func TestChangedFileQueueScope(t *testing.T) {
	var q changedFiles
	for _, err := range []error{context.Canceled, fs.ErrNotExist, sourceFilesystemError(fs.ErrPermission), ErrSourceFileLocked, errOfflineSource} {
		if q.deferRead("file", err) {
			t.Fatal(err)
		}
	}
	if !q.deferRead("file", sourceFilesystemError(fs.ErrNotExist)) {
		t.Fatal("missed interrupted replace")
	}
	q.cost = 8 << 20
	if q.deferRead("overflow", errSourceChanged) {
		t.Fatal("unbounded retry queue")
	}
}

func TestChangedFileRetryValidatesMarker(t *testing.T) {
	f := setup(t)
	item := filepath.Join(f.source, "file")
	marker := filepath.Join(f.source, "marker")
	write(t, item, []byte("one"))
	write(t, marker, []byte("mounted"))
	f.job.Roots[0].Marker = "marker"
	f.job.Roots[0].Exclude = []string{"marker"}
	changed := false
	f.opt.Progress = func(st model.Stats) {
		if !changed && st.CurrentPath == "root/file" {
			changed = true
			write(t, item, []byte("replacement"))
		}
	}
	f.opt.Info = func(msg string) {
		if strings.HasPrefix(msg, "Retrying") {
			if err := os.Rename(marker, marker+".old"); err != nil {
				t.Fatal(err)
			}
			write(t, marker, []byte("different mount"))
		}
	}
	snap, _, err := Backup(t.Context(), f.store, f.vault, f.opt, f.job)
	if err == nil || !strings.Contains(err.Error(), "marker replaced") || snap.ID != "" {
		t.Fatal("source marker substitution accepted", err)
	}
}

func TestChangedFileRechecksDelegation(t *testing.T) {
	f := setup(t)
	write(t, filepath.Join(f.source, "folder", "file"), []byte("data"))
	root, e := os.OpenRoot(f.source)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	for _, denied := range []string{".", "folder", "folder/file"} {
		r := f.job.Roots[0]
		r.CheckSource = func(p string, _ os.FileInfo) bool { return p != filepath.Join(f.source, denied) }
		var w walker
		if w.retryFile(t.Context(), root, r, f.source, "folder/file", "test", protectedPaths{}) == nil {
			t.Fatal(denied)
		}
	}
}

func TestChangingTemporaryFileIsInformational(t *testing.T) {
	for _, name := range []string{"whois.csv.tmp", "api-v1.log", "worker.LOG"} {
		t.Run(name, func(t *testing.T) { checkChangingFile(t, name) })
	}
}
func checkChangingFile(t *testing.T, name string) {
	f := setup(t)
	file := filepath.Join(f.source, name)
	write(t, file, []byte("a"))
	write(t, filepath.Join(f.source, "stable"), []byte("safe"))
	count := 0
	f.opt.Progress = func(st model.Stats) {
		if st.CurrentPath == "root/"+name && st.SkippedSourceEntries == 0 {
			count++
			write(t, file, []byte(strings.Repeat("x", count+1)))
		}
	}
	point, stats := f.backup(t)
	if count != 2 || stats.TransientOmissions != 1 || stats.Files != 1 || point.OmittedEntries() != 1 {
		t.Fatalf("%d %+v", count, stats)
	}
}

func TestDeniedTemporaryFileIsNeverTransient(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX modes")
	}
	f := setup(t)
	file := filepath.Join(f.source, "denied.tmp")
	write(t, file, []byte("private"))
	write(t, filepath.Join(f.source, "stable"), []byte("safe"))
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(file); !errors.Is(err, fs.ErrPermission) {
		t.Skip("test process can bypass file permissions")
	}
	point, stats := f.backup(t)
	if stats.DeniedOmissions != 1 || stats.TransientOmissions != 0 || stats.Files != 1 || point.OmittedEntries() != 1 {
		t.Fatalf("%+v", stats)
	}
}
