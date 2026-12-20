package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sovrel.local/sovrel/internal/filelock"
	"sovrel.local/sovrel/internal/fleet"
	"sovrel.local/sovrel/internal/model"
)

// The CLI and supervisor are different processes. Serialize publication (not
// backup or network I/O) so a late reply cannot put the old binding back, or
// a folder addition overwrite a newer policy revision.
func withPlanWriter(path string, write func() error) error {
	target, err := privateTarget(path + ".console")
	if err != nil {
		return err
	}
	f, err := openOperationLock(filepath.Dir(target), filepath.Base(target)+".lock", 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	deadline := time.Now().Add(time.Second)
	for {
		err = filelock.Lock(f)
		if !errors.Is(err, filelock.ErrBusy) || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	return write()
}

func publishPolicy(path string, m managedPlan, pairing bool) error {
	return withPlanWriter(path, func() error {
		c, err := readConfig(path)
		if err != nil {
			return err
		}
		if binding(c) != m.Binding {
			return errPolicy
		}
		if !pairing {
			old, err := managed(path, c)
			if err != nil || old.Agent != m.Agent || old.Plan != m.Plan || old.Revision > m.Revision {
				return errPolicy
			}
		}
		return privateWrite(path+".console", m)
	})
}

// Compute the exact expected delta from the local CLI arguments, never from
// arbitrary changes in a reloaded YAML file. Live command/timetable bindings
// still use the full new configuration.
func addedFolder(c Config, job model.Job) Config {
	c.Jobs = slices.Clone(c.Jobs)
	if job.Path == "" {
		for i, j := range c.Jobs {
			if j.Name == job.Name {
				c.Jobs[i].Roots = append(slices.Clone(j.Roots), job.Roots[0])
				return c
			}
		}
	}
	c.Jobs = append(c.Jobs, job)
	return c
}

func folderJob(c Config, path, name string, include, exclude []string) model.Job {
	if name == "" {
		name = generatedBackupName(path)
	}
	alias := defaultSourceName(path)
	return model.Job{Name: name, Path: path, Alias: alias, RetentionDays: c.RetentionDays,
		Include: include, Exclude: exclude, Roots: []model.Root{{Name: alias, Path: path, Include: include, Exclude: exclude}}}
}

// An explicit repeat of "source add DIR" can repair a pre-fix addition.
// Only accept a single trailing, default file job for that exact directory.
// Neither a heartbeat nor a generic backup can approve a changed YAML file.
func confirmExistingFolder(path string, c Config, source string, out io.Writer) error {
	last := len(c.Jobs) - 1
	if last < 0 || c.Jobs[last].Path != source {
		return nil
	}
	var current managedPlan
	if err := privateRead(path+".console", &current); os.IsNotExist(err) || err == nil && current.Binding == binding(c) {
		return nil
	} else if err != nil {
		return err
	}
	previous := c
	previous.Jobs = c.Jobs[:last]
	// An empty YAML list and an omitted list had different legacy digests.
	if last == 0 && binding(previous) != current.Binding {
		previous.Jobs = nil
	}
	return keepFolderApproval(path, previous, folderJob(previous, source, "", nil, nil), out)
}

func keepFolderApproval(path string, old Config, job model.Job, out io.Writer) error {
	expected := binding(addedFolder(old, job))
	// Read the latest revision, approval and identity under the writer lock.
	var m managedPlan
	if err := privateRead(path+".console", &m); err != nil {
		return err
	}
	if m.Binding == expected {
		return nil
	}
	plan, err := PlanConfigPath(m.Base, m.Plan)
	if err != nil || m.Base == "" || plan != path || checkSystemAgentPlanAccess(m.Base, path) != nil {
		return errPolicy
	}
	a, err := readConnection(m.Base)
	if os.IsNotExist(err) || err == nil && a.ObserveOnly {
		return nil
	}
	if err != nil || m.Agent == "" || a.ID != m.Agent || !slices.Contains(a.Plans, m.Plan) {
		return errPolicy
	}
	c, err := readConfig(path)
	if err != nil || binding(c) != expected || m.Binding != binding(old) || len(c.Jobs) > fleet.MaxJobs {
		return errPolicy
	}
	source := job.Roots[0].Path
	info, err := os.Lstat(source)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errPolicy
	}
	real, err := filepath.EvalSymlinks(source)
	if err != nil {
		return errPolicy
	}
	for _, protected := range c.options(path).ExcludePaths {
		if strings.EqualFold(source, protected) || sourceContains(protected, source) {
			return errPolicy
		}
		if resolved, e := filepath.EvalSymlinks(protected); e == nil && (strings.EqualFold(real, resolved) || sourceContains(resolved, real)) {
			return errPolicy
		}
	}
	for _, root := range m.Roots {
		if reserved(path, c, root.Path) || strings.EqualFold(real, root.Path) || sourceContains(root.Path, real) || sourceContains(real, root.Path) {
			return errPolicy
		}
	}
	if len(m.Active.Folders) > 0 && m.IDs == nil {
		return errPolicy
	}
	if _, _, err = m.sources(path, c, m.Active.Folders, m.IDs); err != nil {
		return errPolicy
	}
	if m.Status == "pending" {
		// Do not apply a proposal staged for a different source set.
		m.Status = "rejected"
		m.Proposed = fleet.Settings{}
		m.ProposedIDs = nil
		m.BackupPending, m.VerifyPending = false, false
		m.audit(time.Now().UTC())
	}
	m.Binding = expected
	if err = privateWrite(path+".console", m); err != nil {
		return err
	}
	fmt.Fprintln(out, "Console connection preserved. Permissions unchanged.")
	return nil
}

func reportFolderApproval(path string, c Config, job model.Job, out, log io.Writer) {
	if err := keepFolderApproval(path, c, job, out); err != nil {
		fmt.Fprintln(log, "Warning: folder saved locally. Console approval could not be preserved. Review the local plan and permissions.")
	}
}
