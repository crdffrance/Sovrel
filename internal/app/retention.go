package app

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"sovrel.local/sovrel/internal/engine"
	"sovrel.local/sovrel/internal/maint"
	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

func validSnapshotID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 64 && id == strings.ToLower(id) && err == nil
}

func (c Config) retentionPolicy() maint.RetentionPolicy {
	policy := maint.RetentionPolicy{
		Days:     make(map[string]int, len(c.Jobs)+len(c.LegacyRetention)),
		Reviewed: c.ReviewedChanges, Tiers: c.Retention, Pinned: c.PinnedSnapshots,
		TieredJobs: make(map[string]bool, len(c.Jobs)),
	}
	for name, days := range c.LegacyRetention {
		policy.Days[name] = days
	}
	for _, job := range c.Jobs {
		policy.Days[job.Name] = job.RetentionDays
		policy.TieredJobs[job.Name] = job.RetentionDays > 0
	}
	return policy
}

// Refresh the policy under the same lock used to make or remove a pin.
func readLockedRetention(path string, original Config) (Config, error) {
	current, err := readConfig(path)
	if err != nil {
		return current, err
	}
	if current.Host != original.Host || !reflect.DeepEqual(current.Repository, original.Repository) ||
		!reflect.DeepEqual(current.Replica, original.Replica) || current.LocalVault != original.LocalVault {
		return current, errors.New("repository configuration changed; retry")
	}
	pins, err := maintenancePins(current, time.Now())
	if err != nil {
		return current, errors.New("maintenance protection state unavailable, refusing cleanup")
	}
	for id := range pins {
		current.PinnedSnapshots = append(current.PinnedSnapshots, id)
	}
	return current, nil
}

func runRetention(ctx context.Context, path string, args []string, out, log io.Writer) error {
	if len(args) == 0 || len(args) == 1 && args[0] == "show" {
		c, err := readConfig(path)
		if err != nil {
			return err
		}
		if c.CleanupPaused {
			fmt.Fprintln(out, "Emergency hold active. Cleanup paused.")
		}
		if c.Retention == nil {
			fmt.Fprintf(out, "Retention: %d days by default\n", c.RetentionDays)
		} else {
			fmt.Fprintf(out, "Retention: %d daily, %d weekly, %d monthly (UTC)\n", c.Retention.Daily, c.Retention.Weekly, c.Retention.Monthly)
		}
		for _, id := range c.PinnedSnapshots {
			fmt.Fprintf(out, "Pinned snapshot: %s\n", id)
		}
		return nil
	}
	switch args[0] {
	case "pause", "resume":
		if len(args) != 1 {
			return errors.New("use retention pause or retention resume")
		}
		pause := args[0] == "pause"
		if err := editConfigYAML(path, func(root *yaml.Node) error { return setControl(root, "cleanup_paused", pause) }); err != nil {
			return err
		}
		if pause {
			fmt.Fprintln(out, "Cleanup paused for this plan. Backups and verification remain enabled. An active cleanup may finish.")
		} else {
			fmt.Fprintln(out, "Emergency hold released. Change alerts and snapshot pins remain in effect.")
		}
		return nil
	case "set":
		flags := flag.NewFlagSet("retention set", flag.ContinueOnError)
		flags.SetOutput(log)
		var tiers maint.RetentionTiers
		flags.IntVar(&tiers.Daily, "daily", 0, "number of UTC days")
		flags.IntVar(&tiers.Weekly, "weekly", 0, "number of Monday-based UTC weeks")
		flags.IntVar(&tiers.Monthly, "monthly", 0, "number of UTC calendar months")
		days := flags.Int("age-days", 0, "default age limit in days")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected retention arguments")
		}
		var age, tiered bool
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "age-days" {
				age = true
			} else {
				tiered = true
			}
		})
		if age {
			if tiered || *days < 1 || *days > 36500 {
				return errors.New("--age-days must be between 1 and 36500 and used by itself")
			}
		} else if err := tiers.Validate(); err != nil {
			return err
		}
		if err := editConfigYAML(path, func(root *yaml.Node) error {
			if age {
				removeConfigField(root, "retention")
				setConfigScalar(root, "retention_days", strconv.Itoa(*days))
				yamlField(root, "retention_days").Tag = "!!int"
				return nil
			}
			var node yaml.Node
			if err := node.Encode(tiers); err != nil {
				return err
			}
			if previous := yamlField(root, "retention"); previous != nil {
				previous.Content = node.Content
				previous.Kind, previous.Tag = node.Kind, node.Tag
			} else {
				root.Content = append(root.Content, yamlScalar("retention"), &node)
			}
			return nil
		}); err != nil {
			return err
		}
		fmt.Fprintln(out, "Retention saved. Run prune --dry-run to review the planned changes.")
		return nil
	case "acknowledge":
		if len(args) != 2 || !validSnapshotID(args[1]) {
			return errors.New("supply the full snapshot ID to acknowledge")
		}
		return updateSnapshotList(ctx, path, args[1], true, true, out)
	case "pin", "unpin":
		if len(args) != 2 || !validSnapshotID(args[1]) {
			return errors.New("retention pin and unpin require the full snapshot ID")
		}
		return updateSnapshotPin(ctx, path, args[1], args[0] == "pin", out)
	}
	return errors.New("use retention show, retention set --daily N --weekly N --monthly N, or retention pin|unpin|acknowledge SNAPSHOT")
}

func removeConfigField(root *yaml.Node, name string) {
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == name {
			root.Content = slices.Delete(root.Content, i, i+2)
			return
		}
	}
}

func updateSnapshotPin(ctx context.Context, path, id string, pin bool, out io.Writer) error {
	return updateSnapshotList(ctx, path, id, pin, false, out)
}
func updateSnapshotList(ctx context.Context, path, id string, pin, review bool, out io.Writer) (err error) {
	key := "pinned_snapshots"
	if review {
		key = "reviewed_changes"
	}
	c, err := readConfig(path)
	if err != nil {
		return err
	}
	s, err := store.OpenExisting(ctx, c.Repository)
	if err != nil {
		return err
	}
	if closer, ok := s.(io.Closer); ok {
		defer closer.Close()
	}
	v, err := vault.Load(c.LocalVault, c.SecretFile)
	if err != nil {
		return err
	}
	if err := vault.Validate(ctx, s, v); err != nil {
		return err
	}
	lock, err := acquire(ctx, s, v, c.Host, "retention", c.Repository)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.release()) }()
	if _, err := readLockedRetention(path, c); err != nil {
		return err
	}
	var protect string
	if pin {
		snap, err := engine.ReadSnapshot(ctx, s, v, id)
		if err != nil {
			return err
		}
		if review && snap.ChangeAlert == "" {
			return errors.New("no change alert for this point")
		}
		if snap.Host != c.Host {
			return fmt.Errorf("snapshot %s belongs to host %s", id, snap.Host)
		}
		if review {
			points, err := engine.ListSnapshots(ctx, s, v, 2)
			if err != nil {
				return err
			}
			var last time.Time
			for _, candidate := range points {
				if candidate.Host == snap.Host && candidate.Job == snap.Job && candidate.OmittedEntries() == 0 && candidate.ChangeAlert == "" && candidate.Created.Before(snap.Created) && candidate.Created.After(last) {
					last = candidate.Created
					protect = candidate.ID
				}
			}
		}
	}
	if err := editConfigYAML(path, func(root *yaml.Node) error {
		if protect != "" {
			pins := yamlField(root, "pinned_snapshots")
			if pins == nil {
				pins = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
				root.Content = append(root.Content, yamlScalar("pinned_snapshots"), pins)
			}
			if pins.Kind != yaml.SequenceNode {
				return errors.New("pinned_snapshots must be a YAML list")
			}
			if !slices.ContainsFunc(pins.Content, func(n *yaml.Node) bool { return n.Value == protect }) {
				pins.Content = append(pins.Content, yamlScalar(protect))
			}
		}
		pins := yamlField(root, key)
		if pins == nil {
			if !pin {
				return nil
			}
			pins = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			root.Content = append(root.Content, yamlScalar(key), pins)
		}
		if pins.Kind != yaml.SequenceNode {
			return errors.New("pinned_snapshots must be a YAML list")
		}
		if pin {
			if !slices.ContainsFunc(pins.Content, func(n *yaml.Node) bool { return n.Value == id }) {
				pins.Content = append(pins.Content, yamlScalar(id))
			}
		} else {
			pins.Content = slices.DeleteFunc(pins.Content, func(n *yaml.Node) bool { return n.Value == id })
		}
		return nil
	}); err != nil {
		return err
	}
	if review {
		if protect != "" {
			fmt.Fprintf(out, "Pinned prior complete point %s. Verify its contents before relying on it.\n", protect)
		}
		fmt.Fprintf(out, "Changes acknowledged for %s. No files were deleted.\n", id)
	} else if pin {
		fmt.Fprintf(out, "Snapshot pinned: %s\n", id)
	} else {
		fmt.Fprintf(out, "Snapshot unpinned: %s\n", id)
	}
	return nil
}

func validateCompression(profile string) error {
	switch profile {
	case "auto", "balanced", "off":
		return nil
	default:
		return errors.New("compression must be auto, balanced or off")
	}
}

func runCompressionConfig(path string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("use config compression auto|balanced|off")
	}
	if err := validateCompression(args[0]); err != nil {
		return err
	}
	if err := editConfigYAML(path, func(root *yaml.Node) error {
		setConfigScalar(root, "compression", args[0])
		return nil
	}); err != nil {
		return err
	}
	fmt.Fprintf(out, "Compression for future writes: %s\n", args[0])
	return nil
}
