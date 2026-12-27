package fleet

import (
	"crypto/mldsa"
	"strings"
	"testing"
	"time"
)

func TestCatalogInquiry(t *testing.T) {
	now := time.Now()
	k, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	pub := k.Public().(*mldsa.PublicKey).Bytes()
	q := Inquiry{Agent: "agent", Grant: "grant", Binding: "bind", Plan: "default", Nonce: "nonce", Expires: now.Add(time.Minute), Browse: Browse{Kind: "folders", Root: "docs", Path: "annual/été"}}
	signed, err := q.Sign(k)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := signed.Inquiry(pub, "agent", "grant", now); err != nil || result.Path != q.Path {
		t.Fatal(err)
	}
	for _, x := range []struct {
		id, g string
		at    time.Time
	}{{"agent", "", now}, {"other", "grant", now}, {"agent", "revoked", now}, {"agent", "grant", q.Expires}} {
		if _, err := signed.Inquiry(pub, x.id, x.g, x.at); err == nil {
			t.Fatal("wrong scope")
		}
	}
	signed.Payload[0] ^= 1
	if _, err := signed.Inquiry(pub, "agent", "grant", now); err == nil {
		t.Fatal("forgery")
	}
	for _, p := range []string{"..", "a/../x", "a/./b", "/etc", "x\\y", "c:x", "a\u202eb", "x\n", "x//y", strings.Repeat("x", 256)} {
		q.Path = p
		if q.Valid() {
			t.Errorf("accepted %q", p)
		}
	}
	for _, b := range []Browse{{Kind: "tables", Engine: "mysql", Database: "--help"}, {Kind: "tables", Engine: "postgresql", Database: "user=x"}, {Kind: "databases", Engine: "other"}, {Kind: "entries", Snapshot: strings.Repeat("0", 64)}, {Kind: "folders", Root: "data", Offset: -1}} {
		if b.Valid() {
			t.Error(b)
		}
	}
}

func TestOmissionsScope(t *testing.T) {
	for _, kind := range []string{"point", "omissions"} {
		b := Browse{Kind: kind, Source: strings.Repeat("a", 32), Snapshot: strings.Repeat("b", 64)}
		if !b.Valid() {
			t.Fatal(kind)
		}
		b.Path = "other"
		if b.Valid() {
			t.Fatal("unexpected path")
		}
		b.Path = ""
		b.Source = ""
		if b.Valid() {
			t.Fatal("unscoped point")
		}
	}
	for _, n := range []string{"../a", "/etc", "C:/test", "a\\b", "foo/../x", "a\u202eb", "a\n", strings.Repeat("a", 513)} {
		if CatalogOmission(n) {
			t.Fatal(n)
		}
	}
	if !CatalogOmission("Documents/été 2026.log") {
		t.Fatal("valid name")
	}
}
