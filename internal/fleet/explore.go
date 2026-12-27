package fleet

import (
	"crypto/mldsa"
	"io/fs"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const ExploreLifetime = 90 * time.Second
const ExplorePage = 80
const exploreDomain = "sovrel-console-catalog-v1"

type Browse struct {
	Kind, Root, Path, Engine, Database, Snapshot, Source string
	Offset                                               int
}
type Inquiry struct {
	Browse
	Agent, Plan, Binding, Grant, Nonce string
	Expires                            time.Time
}
type CatalogItem struct {
	Name, Kind string
	Size       int64
}
type CatalogPage struct {
	Nonce        string
	Failed, More bool
	Items        []CatalogItem
}

var dbIdentifier = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,62}$")
var snapIdentifier = regexp.MustCompile("^[a-f0-9]{64}$")
var jobIdentifier = regexp.MustCompile("^[a-f0-9]{32}$")

func CatalogName(s string) bool {
	return len(s) <= 255 && utf8.ValidString(s) && s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "\\/:") && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) < 0
}
func (b Browse) Valid() bool {
	if b.Offset < 0 || b.Offset > 1000000 || len(b.Path) > 512 {
		return false
	}
	if b.Path != "" {
		if !fs.ValidPath(b.Path) {
			return false
		}
		for _, part := range strings.Split(b.Path, "/") {
			if !CatalogName(part) {
				return false
			}
		}
	}
	switch b.Kind {
	case "folders":
		return CatalogName(b.Root) && b.Engine == "" && b.Database == "" && b.Source == "" && b.Snapshot == ""
	case "point", "omissions":
		return b.Path == "" && b.Offset == 0 && b.Root == "" && b.Engine == "" && b.Database == "" && snapIdentifier.MatchString(b.Snapshot) && jobIdentifier.MatchString(b.Source)
	case "entries":
		return b.Root == "" && b.Engine == "" && b.Database == "" && snapIdentifier.MatchString(b.Snapshot) && jobIdentifier.MatchString(b.Source)
	case "databases", "tables":
		return b.Root == "" && b.Path == "" && b.Source == "" && b.Snapshot == "" && (b.Engine == "mysql" || b.Engine == "mariadb" || b.Engine == "postgresql") && ((b.Kind == "tables" && dbIdentifier.MatchString(b.Database)) || (b.Kind == "databases" && b.Database == ""))
	}
	return false
}
func (q Inquiry) Sign(key *mldsa.PrivateKey) (Signed, error) {
	if !q.Valid() {
		return Signed{}, invalid
	}
	return signLive(key, exploreDomain, q)
}
func (s Signed) Inquiry(pub []byte, id, grant string, now time.Time) (Inquiry, error) {
	var q Inquiry
	if !s.verifyLive(pub, exploreDomain, &q) || !q.Valid() || q.Agent != id || grant == "" || q.Grant != grant || q.Plan == "" || q.Binding == "" || q.Nonce == "" || !q.Expires.After(now) || q.Expires.After(now.Add(ExploreLifetime)) {
		return Inquiry{}, invalid
	}
	return q, nil
}

// Only a relative, portable display path from an authenticated snapshot.
// Never interpret this value as a local filesystem path.
func CatalogOmission(name string) bool {
	if len(name) > 512 || !fs.ValidPath(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if !CatalogName(part) {
			return false
		}
	}
	return true
}
