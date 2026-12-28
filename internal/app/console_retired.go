package app

import (
	"os"
	"path/filepath"
	"slices"
	"sovrel.local/sovrel/internal/privatefile"
)

// A missing, unreadable or inaccessible configuration isn't a removal.
// Require Sovrel's private, owner-controlled retirement marker.
func removedConsolePlan(base, name string) bool {
	path, err := PlanConfigPath(base, name)
	if err != nil || checkSystemAgentPlanAccess(base, "") != nil || !PlanRemoved(path) {
		return false
	}
	marker := path + ".removed"
	info, err := os.Lstat(marker)
	return err == nil && info.Mode().IsRegular() && ownedConsoleFile(info) &&
		privatefile.Check(marker, info) == nil && privatefile.CheckRootPathForWrite(filepath.Dir(path)) == nil
}

type reconcileRemoved struct{}

// The console cannot unbind an arbitrary plan. Recheck all local evidence
// under the policy lock, including the pairing that sent this request.
func reconcileRemovedPlans(base string, current connection, sent, ack []string) error {
	if len(sent) == 0 {
		return nil
	}
	if !slices.Equal(sent, ack) {
		return errPolicy
	}
	var saved connection
	if err := privateRead(base+".connection", &saved); err != nil {
		return err
	}
	if saved.ID != current.ID || !slices.Equal(saved.Plans, current.Plans) || !slices.Equal(saved.Seed, current.Seed) {
		return errPolicy
	}
	for _, name := range sent {
		if !slices.Contains(saved.Plans, name) || !removedConsolePlan(base, name) {
			return errPolicy
		}
	}
	saved.Plans = slices.DeleteFunc(saved.Plans, func(n string) bool { return slices.Contains(sent, n) })
	return privateWrite(base+".connection", saved)
}
