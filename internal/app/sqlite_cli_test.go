package app

import (
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLiteCLIRoundtrip(t *testing.T) {
	config, _, _ := folderFixture(t, "default")
	folderCommand(t, config, "init")
	src := filepath.Join(t.TempDir(), "live.db")
	db, e := sql.Open("sqlite", src)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("PRAGMA journal_mode=WAL;CREATE TABLE app(k text); INSERT INTO app VALUES('version 1')"); e != nil {
		t.Fatal(e)
	}
	folderCommand(t, config, "database", "add", "--engine", "sqlite", "--database", src, "telemetry")
	folderCommand(t, config, "backup", "telemetry")
	snapshot := strings.Fields(folderCommand(t, config, "snapshots"))[0]
	if _, e = db.Exec("UPDATE app SET k='version 2'"); e != nil {
		t.Fatal(e)
	}
	folderCommand(t, config, "verify", "--full", "--restore-drill")
	dst := filepath.Join(t.TempDir(), "new")
	folderCommand(t, config, "restore", snapshot, "--to", dst)
	copyDB, e := sql.Open("sqlite", filepath.Join(dst, "telemetry.sqlite"))
	if e != nil {
		t.Fatal(e)
	}
	defer copyDB.Close()
	var value string
	if e = copyDB.QueryRow("SELECT k FROM app").Scan(&value); e != nil || value != "version 1" {
		t.Fatal(value, e)
	}
	if e = db.QueryRow("SELECT k FROM app").Scan(&value); e != nil || value != "version 2" {
		t.Fatal(value, e)
	}
}
func TestReconcileCLI(t *testing.T) {
	config, _, _ := folderFixture(t, "default")
	folderCommand(t, config, "init")
	src := t.TempDir()
	folderCommand(t, config, "source", "add", src)
	for _, v := range []string{"before", "after"} {
		if err := os.WriteFile(filepath.Join(src, "note"), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
		folderCommand(t, config, "backup", "--all")
	}
	folderCommand(t, config, "verify", "--full")
	list := strings.Split(strings.TrimSpace(folderCommand(t, config, "snapshots")), "\n")
	if len(list) != 2 {
		t.Fatal(list)
	}
	id := strings.Fields(list[1])[0]
	for _, prefix := range []string{"commits", "snapshots"} {
		if err := os.Remove(filepath.Join(filepath.Dir(config), "repo", prefix, id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := RunCLI(t.Context(), []string{"--config", config, "verify", "--full"}, io.Discard, io.Discard); err == nil {
		t.Fatal("lost history ignored")
	}
	result := folderCommand(t, config, "verify", "--reconcile")
	_, tail, ok := strings.Cut(result, "--accept-loss ")
	if !ok || !strings.Contains(result, id) {
		t.Fatal(result)
	}
	token := strings.TrimSuffix(strings.Fields(tail)[0], ".")
	folderCommand(t, config, "verify", "--reconcile", "--accept-loss", token)
	folderCommand(t, config, "verify", "--full")
}
