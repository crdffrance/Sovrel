package fleet

import (
	"crypto/mldsa"
	"errors"
	"time"
)

// UpdateStatus describes the installed policy. The grant is a binding to the
// local opt-in, current release and channel, never an installer parameter.
type UpdateStatus struct {
	Policy, Grant string
	Busy          bool
	Pending       bool `json:",omitempty"`
	Request       int64
	Result        string
	Cause         string `json:",omitempty"`
}

func ValidUpdateCause(code string) bool {
	switch code {
	case "service", "busy", "policy", "limit", "verification", "timeout", "network", "permission", "certificate", "space", "quota", "readonly", "dns", "restart":
		return true
	}
	return false
}

func (u *UpdateStatus) Valid() bool {
	if u == nil {
		return true
	}
	if u.Cause != "" && (!ValidUpdateCause(u.Cause) || u.Result != "failed" && u.Result != "refused") {
		return false
	}
	if u.Pending && !u.Busy {
		return false
	}
	switch u.Policy {
	case "stable", "preview":
	case "off", "missing", "unsupported", "invalid":
		if u.Grant != "" {
			return false
		}
	default:
		return false
	}
	if u.Grant != "" && !JobID(u.Grant) {
		return false
	}
	switch u.Result {
	case "":
		return u.Request == 0
	case "requested", "running", "restarting":
		return u.Busy && u.Request > 0
	case "current", "updated", "failed", "refused", "incompatible":
		return u.Request > 0
	}
	return false
}

func (r Report) CanUpdate() bool {
	u := r.Update
	if u == nil || !u.Valid() || u.Grant == "" || u.Busy || r.Version == "" {
		return false
	}
	for _, p := range r.Plans {
		if p.Task != "" {
			return false
		}
	}
	return true
}

// No URL, version, flags, channel or remote rollback. Only the local updater
// can select a target. This signature cannot authorize a backup or vice versa.
type UpdateRequest struct {
	Agent, Grant, Nonce string
	ID                  int64
	Issued, Expires     time.Time
}

func (x UpdateRequest) Sign(k *mldsa.PrivateKey) (Signed, error) {
	return signLive(k, "sovrel-update-v1", x)
}
func (s Signed) Update(pub []byte, id, grant string, now time.Time) (UpdateRequest, error) {
	var x UpdateRequest
	if !s.verifyLive(pub, "sovrel-update-v1", &x) || id == "" || x.Agent != id || !JobID(grant) || x.Grant != grant || x.ID <= 0 || len(x.Nonce) < 20 || len(x.Nonce) > 64 || x.Issued.After(now) || !x.Expires.After(now) || x.Expires.Sub(x.Issued) > StartLifetime {
		return UpdateRequest{}, errors.New("invalid agent update request")
	}
	return x, nil
}
