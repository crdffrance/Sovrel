// Package fleet contains the entire remote capability surface. It deliberately
// accepts only bounded backup requests, never commands, destinations, credentials or YAML.
package fleet

import (
	"bytes"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"
)

type Request struct {
	Invite         string
	Key, Proof     []byte
	Host, Platform string
}
type Enrollment struct {
	ID                  string
	Certificate, Signer []byte
}
type Settings struct {
	Backup, DailyTime, Verify string
	Folders                   []string // local alias/relative/path
}
type Policy struct {
	Agent, Plan string
	Revision    int64
	Expires     time.Time
	Settings    Settings
}
type Signed struct{ Payload, Signature []byte }
type Report struct {
	Explore                 string        `json:",omitempty"`
	Page                    *CatalogPage  `json:",omitempty"`
	Update                  *UpdateStatus `json:",omitempty"`
	Host, Platform, Version string
	Plans                   []Status
}

// Inventory is a projection of local policy and health, never credentials,
// endpoints, paths, database names, job names, or raw diagnostic strings.
type Inventory struct {
	Deferred                                                                 bool   `json:",omitempty"`
	ConfiguredCipher                                                         string `json:",omitempty"`
	Files, MySQL, MariaDB, PostgreSQL, Captures                              int
	Storage, Replica, LockMode, ReplicaLockMode, Drill                       string
	LockDays, ReplicaLockDays, Days, Daily, Weekly, Monthly, Pinned, Forever int
	Alerts                                                                   int
	Hold                                                                     bool
	LastDrill, LastReplicaTest                                               time.Time
}
type Point struct {
	Source                                         string `json:",omitempty"`
	ID, Kind                                       string
	Created                                        time.Time
	Files, Bytes, Uploaded, Reused, Saved, Skipped int64
	Alert                                          bool
}

const MaxPoints = 16

type SourceSummary struct {
	Paths []string `json:",omitempty"`
	Table string   `json:",omitempty"`
	Names []string
	Total int
}
type Status struct {
	Omission    string                   `json:",omitempty"`
	SourceNames map[string]SourceSummary `json:",omitempty"`
	Live        *LiveStatus              `json:",omitempty"`
	Inventory   *Inventory               `json:",omitempty"`

	Name, Zone, Task, Issue                     string
	Settings                                    Settings
	Roots                                       []string
	LocalSources                                int
	Next, LastComplete, LastPartial, LastVerify time.Time
	Revision                                    int64
	State                                       string
	Done, Total, Uploaded, BytesPerSecond       int64
	Events                                      []Event
}
type Event struct {
	Omission   string  `json:",omitempty"`
	Trace      *Run    `json:",omitempty"`
	Source     string  `json:",omitempty"`
	Origin     string  `json:",omitempty"`
	Points     []Point `json:",omitempty"`
	PointCount int     `json:",omitempty"`

	At                   time.Time
	Task, Result         string
	DurationMS, Uploaded int64
}
type Answer struct {
	Retired     []string `json:",omitempty"`
	Inquiry     *Signed  `json:",omitempty"`
	Update      *Signed  `json:",omitempty"`
	Automation  []Signed `json:",omitempty"`
	Immediate   *Signed  `json:",omitempty"`
	Policies    []Signed
	Certificate []byte
}

func Decode(r io.Reader, dst any) error {
	data, err := io.ReadAll(io.LimitReader(r, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return errors.New("oversized or unreadable message")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}
func Hash(b []byte) string     { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func (r Request) body() []byte { r.Proof = nil; b, _ := json.Marshal(r); return b }
func (r Request) Code() string { r.Invite = ""; return Hash(r.body())[:12] }
func (r *Request) Prove(key *mldsa.PrivateKey) error {
	r.Key = key.PublicKey().Bytes()
	var err error
	r.Proof, err = key.Sign(rand.Reader, r.body(), &mldsa.Options{Context: "sovrel-enroll-v1"})
	return err
}
func (r Request) Check() (*mldsa.PublicKey, error) {
	pub, e := mldsa.NewPublicKey(mldsa.MLDSA65(), r.Key)
	if e != nil {
		return nil, e
	}
	return pub, mldsa.Verify(pub, r.body(), r.Proof, &mldsa.Options{Context: "sovrel-enroll-v1"})
}
func Sign(key *mldsa.PrivateKey, p Policy) (Signed, error) {
	b, e := json.Marshal(p)
	if e != nil {
		return Signed{}, e
	}
	sig, e := key.Sign(rand.Reader, b, &mldsa.Options{Context: "sovrel-policy-v1"})
	return Signed{b, sig}, e
}
func (s Signed) Open(pub []byte, agent string, now time.Time) (Policy, error) {
	var p Policy
	k, err := mldsa.NewPublicKey(mldsa.MLDSA65(), pub)
	if err != nil || mldsa.Verify(k, s.Payload, s.Signature, &mldsa.Options{Context: "sovrel-policy-v1"}) != nil ||
		Decode(bytes.NewReader(s.Payload), &p) != nil || p.Agent != agent || p.Revision <= 0 || !p.Expires.After(now) || p.Expires.After(now.Add(31*24*time.Hour)) {
		return Policy{}, errors.New("invalid or expired policy")
	}
	return p, nil
}
