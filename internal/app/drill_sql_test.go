package app

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPostgresOfflineDrill(t *testing.T) {
	if os.Getenv("SOVREL_TEST_DOCKER_PG") != "1" {
		t.Skip("requires disposable local PostgreSQL image")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	if err := importDrillSQL(ctx, "postgresql", strings.NewReader("CREATE TABLE t(id INT PRIMARY KEY); INSERT INTO t VALUES (1);")); err != nil {
		t.Fatal(err)
	}
	if err := importDrillSQL(ctx, "postgresql", strings.NewReader("INSERT INTO missing VALUES (1);")); err == nil || !strings.Contains(err.Error(), "import restored dump") {
		t.Fatal("expected SQL import failure", err)
	}
}

func TestOfflineSQLDrill(t *testing.T) {
	if os.Getenv("SOVREL_TEST_DOCKER_SQL") != "1" {
		t.Skip("requires disposable local MariaDB image")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	if err := importDrillSQL(ctx, "mariadb", strings.NewReader("CREATE TABLE t(id INT PRIMARY KEY); INSERT INTO t VALUES (1);")); err != nil {
		t.Fatal(err)
	}
	if err := importDrillSQL(ctx, "mariadb", strings.NewReader("CREATE DATABASE billing; USE billing; CREATE TABLE marker(id INT PRIMARY KEY); INSERT INTO marker VALUES (17); CREATE TABLE check_marker(n INT CHECK(n=1)); INSERT INTO check_marker SELECT COUNT(*) FROM marker WHERE id=17;")); err != nil {
		t.Fatal(err)
	}
	if err := importDrillSQL(ctx, "mariadb", strings.NewReader("INSERT INTO missing VALUES (1);")); err == nil || !strings.Contains(err.Error(), "import restored dump") {
		t.Fatal("expected SQL import failure", err)
	}
}
