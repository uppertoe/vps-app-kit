package testkit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// migrationCases are the migration sets the subprocess test runs, by name.
var migrationCases = map[string]fstest.MapFS{
	"delete-all": {
		"0001_init.sql":   {Data: []byte("CREATE TABLE requests (id INTEGER PRIMARY KEY, body TEXT NOT NULL, status TEXT NOT NULL CHECK (status IN ('open', 'closed')));\nCREATE TABLE notes (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, body TEXT NOT NULL);")},
		"0002_season.sql": {Data: []byte("-- Starts the new season with a clean inbox.\nDELETE FROM requests;")},
	},
	"additive": {
		"0001_init.sql":    {Data: []byte("CREATE TABLE requests (id INTEGER PRIMARY KEY, body TEXT NOT NULL, created_at TEXT NOT NULL);")},
		"0002_more.sql":    {Data: []byte("ALTER TABLE requests ADD COLUMN status TEXT NOT NULL DEFAULT 'open';\nCREATE INDEX requests_status ON requests(status);\nCREATE TABLE tags (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);")},
		"0003_rebuild.sql": {Data: []byte("CREATE TABLE requests_new (id INTEGER PRIMARY KEY, body TEXT NOT NULL, created_at TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'open');\nINSERT INTO requests_new SELECT id, body, created_at, status FROM requests;\nDROP TABLE requests;\nALTER TABLE requests_new RENAME TO requests;\nALTER TABLE tags RENAME COLUMN name TO label;\nALTER TABLE tags RENAME TO labels;")},
	},
	"swap-column": {
		"0001_init.sql": {Data: []byte("CREATE TABLE requests (id INTEGER PRIMARY KEY, body TEXT NOT NULL);")},
		"0002_swap.sql": {Data: []byte("ALTER TABLE requests ADD COLUMN summary TEXT NOT NULL DEFAULT '';\nALTER TABLE requests DROP COLUMN body;")},
	},
	"marked": {
		"0001_init.sql":   {Data: []byte("CREATE TABLE requests (id INTEGER PRIMARY KEY, body TEXT NOT NULL);")},
		"0002_season.sql": {Data: []byte("-- destroys-data: the owner clears the inbox at the start of each season\nDELETE FROM requests;")},
	},
	"not-null": {
		"0001_init.sql": {Data: []byte("CREATE TABLE requests (id INTEGER PRIMARY KEY, body TEXT NOT NULL);")},
		"0002_bad.sql":  {Data: []byte("ALTER TABLE requests ADD COLUMN owner TEXT NOT NULL;")},
	},
}

// TestMigrationsCase runs one case when TESTKIT_MIGRATION_CASE names it.
func TestMigrationsCase(t *testing.T) {
	name := os.Getenv("TESTKIT_MIGRATION_CASE")
	if name == "" {
		t.Skip("run by TestMigrations")
	}
	Migrations(t, migrationCases[name], MigrationOptions{Decisions: os.Getenv("TESTKIT_DECISIONS")})
}

func runMigrationCase(t *testing.T, name, decisions string) (string, bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMigrationsCase$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), "TESTKIT_MIGRATION_CASE="+name, "TESTKIT_DECISIONS="+decisions)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func TestMigrations(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "_index.md")
	if out, ok := runMigrationCase(t, "delete-all", ""); ok || !strings.Contains(out, "migrations: 0002_season.sql: destroys existing data") || !strings.Contains(out, "requests held 3 rows and now holds 0") || !strings.Contains(out, "notes held 3 rows") {
		t.Errorf("a migration that deletes every request passed:\n%s", out)
	}
	if out, ok := runMigrationCase(t, "additive", ""); !ok {
		t.Errorf("additive migrations, a rebuild and renames failed:\n%s", out)
	}
	if out, ok := runMigrationCase(t, "swap-column", ""); ok || !strings.Contains(out, "requests.body") {
		t.Errorf("a dropped column replaced by a new one passed:\n%s", out)
	}
	if out, ok := runMigrationCase(t, "not-null", ""); ok || !strings.Contains(out, "fails on a database that holds rows") {
		t.Errorf("a migration that fails on rows passed:\n%s", out)
	}
	// The marker without a decision fails; with a provisional or a
	// confirmed decision naming the migration, it passes.
	if out, ok := runMigrationCase(t, "marked", log); ok || !strings.Contains(out, "cannot be read") {
		t.Errorf("a marker without a decisions log passed:\n%s", out)
	}
	os.WriteFile(log, []byte("1. provisional: HARD: destroys-data: 0003_other.sql: not this one\n"), 0o644)
	if out, ok := runMigrationCase(t, "marked", log); ok || !strings.Contains(out, "has no line naming it") {
		t.Errorf("a decision naming another migration counted:\n%s", out)
	}
	for _, line := range []string{
		"8. provisional: HARD: destroys-data: 0002_season.sql: the owner clears the inbox each season",
		"8. destroys-data: 0002_season.sql — the owner clears the inbox each season",
	} {
		os.WriteFile(log, []byte("# Decisions\n\n"+line+"\n"), 0o644)
		if out, ok := runMigrationCase(t, "marked", log); !ok {
			t.Errorf("%q did not let the marked migration pass:\n%s", line, out)
		}
	}
}
