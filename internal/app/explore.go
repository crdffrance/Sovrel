package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/vault"
)

type RestoreTicket struct {
	Snapshot, Path, Destination string
	Paths                       []string
}

func (t RestoreTicket) key() string {
	if len(t.Paths) > 0 {
		return maint.RestoreSelectionKey(t.Paths)
	}
	if t.Path == "." {
		return ""
	}
	return t.Path
}
func ticketPath(c Config, v *vault.Vault) string {
	return filepath.Join(c.CacheDir, v.Fingerprint(), "resume.restore")
}
func saveTicket(c Config, v *vault.Vault, t RestoreTicket) error {
	if !filepath.IsAbs(t.Destination) || !validSnapshotID(t.Snapshot) {
		return nil
	}
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if len(b) > 128<<10 {
		return errors.New("restore selection too large")
	}
	encrypted, err := v.Seal("local/restore-ticket", b)
	if err != nil {
		return err
	}
	path := ticketPath(c, v)
	return saveAgentRecord(filepath.Dir(path), path, encrypted)
}
func finishTicket(c Config, v *vault.Vault, n int64, elapsed time.Duration) {
	if n >= 1<<20 && elapsed > 0 {
		_ = writeSummary(c, "restore-rate", int64(float64(n)/elapsed.Seconds()))
	}
	_ = os.Remove(ticketPath(c, v))
}
func (h DesktopHistory) RestoreRate() int64 {
	if h.Recovery != nil {
		return 0
	}
	c, err := readConfig(h.ConfigPath)
	if err != nil {
		return 0
	}
	var rate int64
	_ = readSummary(c, "restore-rate", &rate)
	return rate
}
func (h DesktopHistory) ResumeTicket() (t RestoreTicket, err error) {
	if h.Recovery != nil {
		return t, errors.New("reopen the original recovery destination to resume")
	}
	c, err := readConfig(h.ConfigPath)
	if err != nil {
		return t, err
	}
	v, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return t, err
	}
	path := ticketPath(c, v)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 256<<10 {
		return t, errors.New("no interrupted restore found for this plan")
	}
	b, err := readDaemonStateFile(path)
	if err != nil {
		return t, err
	}
	b, err = v.Open("local/restore-ticket", b)
	if err != nil {
		return t, err
	}
	if err = json.Unmarshal(b, &t); err != nil {
		return t, err
	}
	id, err := maint.PendingRestore(t.Destination, v, t.key())
	if err != nil {
		return t, err
	}
	if id == "" || id != t.Snapshot {
		return t, errors.New("no matching interrupted restore at this destination")
	}
	return t, nil
}

func (h DesktopHistory) Preview(ctx context.Context, id, name string) ([]byte, error) {
	s, v, _, close, err := h.open(ctx)
	if err != nil {
		return nil, err
	}
	defer close()
	return maint.Preview(ctx, s, v, id, name)
}

type Differences struct {
	Added, Modified, Missing, Moved int
	Partial                         bool
	Samples                         []string
}

func (h DesktopHistory) Compare(ctx context.Context, before, after string) (d Differences, err error) {
	s, v, _, close, err := h.open(ctx)
	if err != nil {
		return d, err
	}
	defer close()
	a, err := engine.ReadSnapshot(ctx, s, v, before)
	if err != nil {
		return d, err
	}
	b, err := engine.ReadSnapshot(ctx, s, v, after)
	if err != nil {
		return d, err
	}
	if a.Host != b.Host || a.Job != b.Job {
		return d, errors.New("choose two restore points from the same source")
	}
	return compareEntries(ctx, a, b)
}

// Match only unique, identical regular files that disappeared and appeared
// at different paths. Never infer moves across omissions or ambiguous copies.
func compareEntries(ctx context.Context, a, b model.Snapshot) (d Differences, err error) {
	d.Partial = a.OmittedEntries() != 0 || b.OmittedEntries() != 0
	add := func(kind, name string) {
		if len(d.Samples) < 500 {
			d.Samples = append(d.Samples, kind+"  "+name)
		}
	}
	old := map[string]*model.Entry{}
	for i := range a.Entries {
		e := &a.Entries[i]
		old[e.Path] = e
	}
	type match struct {
		prior              *model.Entry
		oldCount, newCount int
		stillHere          bool
	}
	candidates := make(map[string]match)
	// Repeated first chunks can make a match ambiguous. The full sequence
	// must still match. Only allocate the index if there are new paths.
	if !d.Partial {
		for _, e := range b.Entries {
			if ctx.Err() != nil {
				return d, ctx.Err()
			}
			if old[e.Path] == nil && e.Kind == "file" && len(e.Chunks) > 0 {
				candidates[e.Chunks[0]] = match{}
			}
		}
	}
	if len(candidates) > 0 {
		for _, e := range a.Entries {
			if e.Kind != "file" || len(e.Chunks) == 0 {
				continue
			}
			if m, ok := candidates[e.Chunks[0]]; ok {
				m.prior = old[e.Path]
				m.oldCount++
				candidates[e.Chunks[0]] = m
			}
		}
		for _, e := range b.Entries {
			if prev := old[e.Path]; prev != nil && prev.Kind == "file" && len(prev.Chunks) > 0 {
				if m, ok := candidates[prev.Chunks[0]]; ok {
					m.stillHere = true
					candidates[prev.Chunks[0]] = m
				}
			}
			if e.Kind != "file" || len(e.Chunks) == 0 {
				continue
			}
			if m, ok := candidates[e.Chunks[0]]; ok {
				m.newCount++
				candidates[e.Chunks[0]] = m
			}
		}
	}
	for _, e := range b.Entries {
		if ctx.Err() != nil {
			return d, ctx.Err()
		}
		prev := old[e.Path]
		if prev == nil {
			if e.Kind == "file" && len(e.Chunks) > 0 {
				m := candidates[e.Chunks[0]]
				if m.oldCount == 1 && m.newCount == 1 && !m.stillHere && m.prior.Size == e.Size && slices.Equal(m.prior.Chunks, e.Chunks) {
					d.Moved++
					add("→", m.prior.Path+" → "+e.Path)
					delete(old, m.prior.Path)
					continue
				}
			}
			d.Added++
			add("+", e.Path)
		} else if prev.Kind != e.Kind || prev.Mode != e.Mode || prev.UID != e.UID || prev.GID != e.GID || !maps.EqualFunc(prev.Attributes, e.Attributes, bytes.Equal) || prev.Target != e.Target || prev.Size != e.Size || !slices.Equal(prev.Chunks, e.Chunks) {
			d.Modified++
			add("~", e.Path)
		}
		delete(old, e.Path)
	}
	for _, e := range a.Entries {
		if old[e.Path] != nil {
			d.Missing++
			add("−", e.Path)
		}
	}
	return d, nil
}
