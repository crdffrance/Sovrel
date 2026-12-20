package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
	"sovrel.local/sovrel/internal/privatefile"
)

// No network goroutine writes config.yaml or touches a repository.
// Serialize policy publication with the scheduler and durable receipts.
var policyLock sync.Mutex
var errPolicy = errors.New("console request outside local permissions")

type allowedTree struct{ Path, ID string }
type managedPlan struct {
	Base, Agent, Plan, Binding   string
	Roots                        map[string]allowedTree
	Active                       fleet.Settings
	IDs, ProposedIDs             map[string]string
	History                      []policyEvent
	Revision                     int64
	Status                       string
	Received, Expires, NotBefore time.Time
	Proposed                     fleet.Settings
	BackupPending, VerifyPending bool
}

type policyEvent struct {
	Revision int64
	At       time.Time
	State    string
}

func (m *managedPlan) audit(now time.Time) {
	m.History = append(m.History, policyEvent{m.Revision, now, m.Status})
	if len(m.History) > 128 {
		m.History = m.History[len(m.History)-128:]
	}
}

// The Linux system unit mounts /etc read-only. Keep its credentials and
// locally granted permissions there. Only mutable, non-secret state belongs
// on the service's existing writable volume. Never redirect a custom profile.
const consoleStateDir = "/var/lib/sovrel/console"

func systemRecord(path string) string {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return path
	}
	if filepath.Clean(path) != path {
		return path
	}
	suffix := filepath.Ext(path)
	switch suffix {
	case ".connection-status", ".last-start", ".last-update", ".console", ".timetable":
	default:
		return path
	}
	config := strings.TrimSuffix(path, suffix)
	const base = "/etc/sovrel/config.yaml"
	name := "default"
	if config != base {
		name = filepath.Base(filepath.Dir(config))
		if name == "default" || !validPlanName(name) || config != filepath.Join(plansRoot(base), name, "config.yaml") {
			return path
		}
	}
	return filepath.Join(consoleStateDir, name+suffix)
}
func readRecordPath(path string) string {
	target := systemRecord(path)
	if target != path {
		if _, err := os.Lstat(target); os.IsNotExist(err) {
			return path
		}
	}
	return target
}
func privateRead(path string, dst any) error {
	path = readRecordPath(path)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !ownedConsoleFile(info) || privatefile.Check(path, info) != nil {
		return errPolicy
	}
	if err = privatefile.CheckRootPathForWrite(filepath.Dir(path)); err != nil {
		return err
	}
	b, e := readDaemonStateFile(path)
	if e != nil {
		return e
	}
	return fleet.Decode(bytes.NewReader(b), dst)
}
func privateTarget(path string) (string, error) {
	target := systemRecord(path)
	if target != path {
		if err := privatefile.CheckRootPathForWrite(consoleStateDir); err != nil {
			return "", err
		}
		if err := os.Mkdir(consoleStateDir, 0700); err != nil && !os.IsExist(err) {
			return "", err
		}
		info, err := os.Lstat(consoleStateDir)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return "", errPolicy
		}
		path = target
	}
	dir := filepath.Dir(path)
	if e := privatefile.CheckRootPathForWrite(dir); e != nil {
		return "", e
	}
	return path, nil
}
func privateWrite(path string, value any) error {
	path, e := privateTarget(path)
	if e != nil {
		return e
	}
	dir := filepath.Dir(path)
	b, e := json.Marshal(value)
	if e != nil {
		return e
	}
	if len(b) > maxDaemonRecordSize {
		return errPolicy
	}
	f, e := os.CreateTemp(dir, ".sovrel-fleet-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = privatefile.RestrictOpen(f, 0600); e != nil {
		return e
	}
	if _, e = f.Write(b); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return publishDaemonState(f.Name(), path)
}
func binding(c Config) string {
	// Local changes supersede delegated settings. Never send this digest.
	b, _ := json.Marshal([]any{c.Host, c.Repository, c.LocalVault, c.Jobs, c.BackupInterval, c.BackupTime, c.VerifyInterval, c.ProtectedPaths, c.SourceSnapshots})
	return fleet.Hash(b)
}
func localSettings(c Config) fleet.Settings {
	return fleet.Settings{Backup: backupScheduleLabel(c), Verify: maintenanceScheduleLabel(c.VerifyInterval), DailyTime: c.BackupTime}
}
func managed(path string, c Config) (managedPlan, error) {
	var m managedPlan
	e := privateRead(path+".console", &m)
	if e == nil && m.Binding != binding(c) {
		return m, errPolicy
	}
	return m, e
}
func effectiveSchedule(path string, c Config) Config {
	if m, e := managed(path, c); e == nil {
		c.consoleNotBefore = m.NotBefore
		c.BackupInterval = m.Active.Backup
		c.BackupTime = m.Active.DailyTime
		c.VerifyInterval = m.Active.Verify
	}
	return c
}
func cadence(value string) time.Duration {
	if value == "daily" {
		return 24 * time.Hour
	}
	d, _ := parseScheduleInterval(value)
	return d
}
func allowedCadence(base, new string, min time.Duration) bool {
	if base == new {
		return true
	}
	return cadence(new) >= min && cadence(new) <= cadence(base)
}
func (m managedPlan) validate(path string, c Config, v fleet.Settings) error {
	base := localSettings(c)
	if (len(v.Folders) > 0 && c.SourceSnapshots == "vss-required") || len(v.Folders) > 32 || v.Backup == "" || v.Verify == "" || v.DailyTime == "" || v.Verify == "daily" ||
		(AgentSchedule{Backup: v.Backup, DailyTime: v.DailyTime, Verify: v.Verify}).Validate() != nil ||
		!allowedCadence(base.Backup, v.Backup, time.Hour) || !allowedCadence(base.Verify, v.Verify, time.Hour) ||
		(v.Backup == "off" && (len(v.Folders) != 0 || v.DailyTime != base.DailyTime)) {
		return errPolicy
	}
	_, _, err := m.sources(path, c, v.Folders, nil)
	return err
}
func reserved(path string, c Config, folder string) bool {
	for _, protected := range append(c.options(path).ExcludePaths, filepath.Dir(path), filepath.Dir(c.LocalVault)) {
		if protected == "" || protected == "." {
			continue
		}
		if strings.EqualFold(folder, protected) || sourceContains(protected, folder) || sourceContains(folder, protected) {
			return true
		}
	}
	for _, job := range c.Jobs {
		for _, root := range job.Roots {
			if strings.EqualFold(folder, root.Path) || sourceContains(root.Path, folder) || sourceContains(folder, root.Path) {
				return true
			}
		}
	}
	return false
}
func allowTree(path string, c Config, dir string) (allowedTree, error) {
	return checkedTree(path, c, dir, "")
}

func checkedTree(path string, c Config, dir, previous string) (allowedTree, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Dir(dir) == dir || strings.HasPrefix(dir, "\\\\") {
		return allowedTree{}, errPolicy
	}
	if reserved(path, c, dir) {
		return allowedTree{}, errPolicy
	}
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || real != dir {
		return allowedTree{}, errPolicy
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() {
		return allowedTree{}, errPolicy
	}
	id, e := directoryIdentity(dir, info, previous)
	return allowedTree{dir, id}, e
}
func (m managedPlan) sources(path string, c Config, folders []string, pinned map[string]string) ([]model.Job, map[string]string, error) {
	var jobs []model.Job
	ids := map[string]string{}
	for _, v := range folders {
		alias, rel, ok := strings.Cut(v, "/")
		anchor, found := m.Roots[alias]
		if !ok || !found || len(v) > 512 || rel == "." || !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\:\x00\r\n") || !filepath.IsLocal(filepath.FromSlash(rel)) {
			return nil, nil, errPolicy
		}
		actual, e := checkedTree(path, c, anchor.Path, anchor.ID)
		if e != nil || actual != anchor {
			return nil, nil, errPolicy
		}
		dir := anchor.Path
		for _, part := range strings.Split(rel, "/") {
			dir = filepath.Join(dir, part)
			info, e := os.Lstat(dir)
			if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !sameTree(anchor.ID, dir, info) {
				return nil, nil, errPolicy
			}
		}
		if !sameMount(anchor.Path, dir) || reserved(path, c, dir) {
			return nil, nil, errPolicy
		}
		real, e := filepath.EvalSymlinks(dir)
		if e != nil || real != dir {
			return nil, nil, errPolicy
		}
		st, e := os.Lstat(dir)
		if e != nil {
			return nil, nil, errPolicy
		}
		id, e := directoryIdentity(dir, st, pinned[v])
		if e != nil || pinned != nil && pinned[v] != id {
			return nil, nil, errPolicy
		}
		for _, old := range jobs {
			if strings.EqualFold(old.Path, dir) || sourceContains(old.Path, dir) || sourceContains(dir, old.Path) {
				return nil, nil, errPolicy
			}
		}
		ids[v] = id
		name := delegatedJobName(dir)
		for _, j := range c.Jobs {
			if j.Name == name {
				return nil, nil, errPolicy
			}
		}
		root := model.Root{Name: name, Path: dir, Cautious: true}
		root.CheckSource = func(p string, info os.FileInfo) bool {
			if p != dir && !sourceContains(dir, p) {
				return false
			}
			if p == dir && !sameSourceDirectory(dir, st, info, id) {
				return false
			}
			return checkTreeEntry(anchor, p, info)
		}
		jobs = append(jobs, model.Job{Name: name, Alias: name, Path: dir, RetentionDays: c.RetentionDays, Roots: []model.Root{root}})
	}
	return jobs, ids, nil
}
func (m *managedPlan) stage(path string, c Config, p fleet.Policy, now time.Time) error {
	if p.Plan != m.Plan || p.Agent != m.Agent || p.Revision <= m.Revision || !p.Expires.After(now) {
		return errPolicy
	}
	m.Revision = p.Revision
	m.Received = now
	m.Expires = p.Expires
	m.Status = "rejected"
	m.Proposed = fleet.Settings{}
	m.BackupPending = false
	m.VerifyPending = false
	if err := m.validate(path, c, p.Settings); err != nil {
		return err
	}
	_, ids, e := m.sources(path, c, p.Settings.Folders, nil)
	if e != nil {
		return e
	}
	m.ProposedIDs = ids
	m.Proposed = p.Settings
	m.BackupPending = m.Active.Backup != p.Settings.Backup || m.Active.DailyTime != p.Settings.DailyTime || !slices.Equal(m.Active.Folders, p.Settings.Folders)
	m.VerifyPending = m.Active.Verify != p.Settings.Verify
	m.Status = "pending"
	if !m.BackupPending && !m.VerifyPending {
		m.Status = "applied"
	}
	return nil
}
func (m *managedPlan) promote(path string, c Config, task string, start, finish time.Time) bool {
	if m.Status != "pending" || !start.After(m.Received) || m.Binding != binding(c) {
		return false
	}
	if !m.Expires.After(finish) || m.validate(path, c, m.Proposed) != nil {
		m.Status = "rejected"
		return true
	}
	switch {
	case task == "backup" && m.BackupPending:
		_, ids, e := m.sources(path, c, m.Proposed.Folders, m.ProposedIDs)
		if e != nil {
			m.Status = "rejected"
			return true
		}
		m.IDs = ids
		// A newly selected daily slot may be minutes away across midnight.
		if m.Active.Backup != m.Proposed.Backup || m.Active.DailyTime != m.Proposed.DailyTime {
			m.NotBefore = finish.Add(time.Hour)
		}
		m.Active.Backup = m.Proposed.Backup
		m.Active.DailyTime = m.Proposed.DailyTime
		m.Active.Folders = m.Proposed.Folders
		m.BackupPending = false
	case task == "verify" && m.VerifyPending:
		m.Active.Verify = m.Proposed.Verify
		m.VerifyPending = false
	default:
		return false
	}
	if !m.BackupPending && !m.VerifyPending {
		m.Status = "applied"
	}
	return true
}
func promoteAfterSuccess(path, task string, start, finish time.Time) error {
	policyLock.Lock()
	defer policyLock.Unlock()
	if _, e := os.Lstat(readRecordPath(path + ".console")); os.IsNotExist(e) {
		return nil
	}
	c, e := readConfig(path)
	if e != nil {
		return e
	}
	m, e := managed(path, c)
	if e != nil {
		return e
	}
	if m.Status != "pending" {
		return nil
	}
	var identity connection
	if privateRead(m.Base+".connection", &identity) != nil || identity.ID != m.Agent || identity.ObserveOnly {
		return nil
	}
	if !m.promote(path, c, task, start, finish) {
		return nil
	}
	m.audit(finish)
	if e = publishPolicy(path, m, false); e != nil {
		return fmt.Errorf("save policy: %w", e)
	}
	return nil
}
