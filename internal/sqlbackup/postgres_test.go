package sqlbackup

import (
	"sovrel.local/sovrel/internal/model"
	"strings"
	"testing"
)

func TestPostgresScope(t *testing.T) {
	db := model.Database{Engine: "postgresql", Name: "example", Table: "Valid_Table1", PGHost: "db.example.com"}
	if err := ValidateScope(db); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGPASSWORD", "sentinel")
	env := strings.Join(pgEnvironment(db), " ")
	if !strings.Contains(env, "PGSSLMODE=verify-full") || strings.Contains(env, "sentinel") {
		t.Fatal("unexpected libpq environment")
	}
	for _, value := range []string{"*", "a.b", "id\n", "t|u", "a[1]", "--role", "name balance"} {
		db.Table = value
		if ValidateScope(db) == nil {
			t.Fatal(value)
		}
	}
	db.Table = ""
	for _, value := range []string{"postgres://remote/db", "--help", "host=foo"} {
		db.Name = value
		if ValidateScope(db) == nil {
			t.Fatal(value)
		}
	}
}
