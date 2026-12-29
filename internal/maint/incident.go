package maint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"sovrel.local/sovrel/internal/store"
	"sovrel.local/sovrel/internal/vault"
)

// Receipts are audit records only. Never consult a receipt as permission to
// ignore missing objects on a subsequent run, even for the same snapshot.
type Incident struct {
	Missing, Surviving []string
	Token              string
}
type review struct {
	confirm string
	plan    Incident
}

func (r *review) prepare(v *vault.Vault, missing []string, current map[string]bool) error {
	if len(missing) == 0 {
		return errors.New("no unexpired losses to reconcile")
	}
	if len(current) == 0 {
		return errors.New("no surviving backup to validate")
	}
	slices.Sort(missing)
	r.plan = Incident{Missing: missing, Surviving: sortedKeys(current)}
	data, err := json.Marshal(r.plan)
	if err != nil {
		return err
	}
	r.plan.Token = v.ID("local/confirm-lost-history/v1", data)
	if r.confirm != "" && r.confirm != r.plan.Token {
		return errors.New("confirmation mismatch or inventory changed; preview the incident again")
	}
	return nil
}

func (r *review) record(ctx context.Context, s store.Store, v *vault.Vault) error {
	ids, err := objectIDs(ctx, s, "commits/")
	if err != nil {
		return err
	}
	slices.Sort(ids)
	if !slices.Equal(ids, r.plan.Surviving) {
		return errors.New("inventory changed during verification")
	}
	key := "health/reconciliations/" + r.plan.Token
	data, err := json.Marshal(r.plan)
	if err != nil {
		return err
	}
	sealed, err := v.Seal(key, data)
	if err != nil {
		return err
	}
	if err = s.PutNew(ctx, key, sealed); err != nil && !errors.Is(err, store.ErrExists) {
		return err
	}
	raw, err := s.Get(ctx, key)
	if err != nil {
		return err
	}
	checked, err := v.Open(key, raw)
	if err != nil || !bytes.Equal(checked, data) {
		return fmt.Errorf("invalid incident record %s", key)
	}
	return nil
}

// Reconcile requires the exclusive repository lock. Empty confirmation is a
// preview. Neither mode creates a repository, expires snapshots or prunes data.
func Reconcile(ctx context.Context, s store.Store, v *vault.Vault, dir string, days, workers int, confirm string, progress func(int, int), report func(RestoreTestResult)) (Incident, error) {
	r := &review{confirm: confirm}
	err := verifyReview(ctx, s, v, dir, days, 0, true, progress, report, nil, r, workers)
	return r.plan, err
}
