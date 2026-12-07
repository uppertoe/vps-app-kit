package testkit_test

// Reviewer tests for testkit.Migrations, written from DESIGN.md (guard 1)
// without reading the implementation. Each case runs testkit.Migrations in a
// child copy of the test binary, because the guard reports through t.Errorf,
// and the parent asserts on the child's exit status and output.

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/testkit"
)

// reviewerCaseEnv names the case the child runs.
const reviewerCaseEnv = "REVIEWER_MIGRATIONS_CASE"

// base is a schema with a parent, a child that cascades, NOT NULL and
// UNIQUE columns, a nullable column and name hints (email, *_at).
const base = `CREATE TABLE people (
	id INTEGER PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE TABLE notes (
	id INTEGER PRIMARY KEY,
	person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
	title TEXT NOT NULL,
	body TEXT
);
`

type migCase struct {
	files map[string]string
	// decisions, when set, is written to a file in t.TempDir() and named
	// in MigrationOptions.Decisions.
	decisions string
	// opts adjusts the options; it may set Seed, Rows and From.
	opts func(t *testing.T, o *testkit.MigrationOptions)
	// after runs in the child once Migrations has returned.
	after func(t *testing.T)
	// fail says the guard must fail the child.
	fail bool
	// want are substrings the child's output must hold.
	want []string
}

func mapFS(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for name, body := range files {
		m[name] = &fstest.MapFile{Data: []byte(body), Mode: 0o644}
	}
	return m
}

// with returns base as 0001 plus the given later files.
func with(more map[string]string) map[string]string {
	out := map[string]string{"0001_init.sql": base}
	for k, v := range more {
		out[k] = v
	}
	return out
}

// seedCalls records the Seed calls made in the seed-arguments cases.
var seedCalls []string

func migCases() map[string]migCase {
	return map[string]migCase{
		// Rule 5: a table that holds fewer rows than before is a loss.
		"delete-all": {
			files: with(map[string]string{"0002_clear_notes.sql": "DELETE FROM notes;\n"}),
			fail:  true, want: []string{"migrations: 0002_clear_notes.sql:", "notes"},
		},
		// Rule 5: a DELETE with a WHERE that removes some rows is a loss.
		"delete-some": {
			files: with(map[string]string{"0002_trim_notes.sql": "DELETE FROM notes WHERE id IN (SELECT id FROM notes ORDER BY id LIMIT 1);\n"}),
			fail:  true, want: []string{"migrations: 0002_trim_notes.sql:", "notes"},
		},
		// Rule 5: a column holding fewer non-NULL values is a loss (the
		// generator must fill nullable columns for this to be seen).
		"update-null": {
			files: with(map[string]string{"0002_blank_body.sql": "UPDATE notes SET body = NULL;\n"}),
			fail:  true, want: []string{"migrations: 0002_blank_body.sql:", "body"},
		},
		// Rule 5: a table that is gone with no new table holding its rows is a loss.
		"drop-table": {
			files: with(map[string]string{"0002_drop_notes.sql": "DROP TABLE notes;\n"}),
			fail:  true, want: []string{"migrations: 0002_drop_notes.sql:", "notes"},
		},
		// Rule 5: a column that is gone with no new column holding its values is a loss.
		"drop-column": {
			files: with(map[string]string{"0002_drop_body.sql": "ALTER TABLE notes DROP COLUMN body;\n"}),
			fail:  true, want: []string{"migrations: 0002_drop_body.sql:", "body"},
		},
		// Rule 5: a table rebuilt in place that keeps every row and value is not a loss.
		"rebuild-keeps-data": {
			files: with(map[string]string{"0002_rebuild_notes.sql": `CREATE TABLE notes_new (
	id INTEGER PRIMARY KEY,
	person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
	title TEXT NOT NULL CHECK (length(title) < 100000),
	body TEXT
);
INSERT INTO notes_new (id, person_id, title, body) SELECT id, person_id, title, body FROM notes;
DROP TABLE notes;
ALTER TABLE notes_new RENAME TO notes;
`}),
		},
		// Rule 5: a rebuild that leaves a column behind loses that column.
		"rebuild-drops-column": {
			files: with(map[string]string{"0002_rebuild_notes.sql": `CREATE TABLE notes_new (
	id INTEGER PRIMARY KEY,
	person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
	title TEXT NOT NULL
);
INSERT INTO notes_new (id, person_id, title) SELECT id, person_id, title FROM notes;
DROP TABLE notes;
ALTER TABLE notes_new RENAME TO notes;
`}),
			fail: true, want: []string{"migrations: 0002_rebuild_notes.sql:", "body"},
		},
		// Rules 1 and 5: rebuilding a parent with foreign keys on cascades
		// the DROP to the child rows, which is a real loss on a server too.
		"rebuild-parent-cascades": {
			files: with(map[string]string{"0002_rebuild_people.sql": `CREATE TABLE people_new (
	id INTEGER PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	created_at TEXT NOT NULL
);
INSERT INTO people_new SELECT id, email, name, created_at FROM people;
DROP TABLE people;
ALTER TABLE people_new RENAME TO people;
`}),
			fail: true, want: []string{"migrations: 0002_rebuild_people.sql:", "notes"},
		},
		// Rule 5: a renamed table is not a loss.
		"rename-table": {
			files: with(map[string]string{"0002_rename_notes.sql": "ALTER TABLE notes RENAME TO memos;\n"}),
		},
		// Rule 5: a renamed column is not a loss.
		"rename-column": {
			files: with(map[string]string{"0002_rename_body.sql": "ALTER TABLE notes RENAME COLUMN body TO text;\n"}),
		},
		// Rule 5: an additive migration loses nothing.
		"additive": {
			files: with(map[string]string{"0002_more.sql": `ALTER TABLE notes ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;
CREATE TABLE tags (id INTEGER PRIMARY KEY, note_id INTEGER NOT NULL REFERENCES notes(id), label TEXT NOT NULL);
CREATE INDEX notes_person ON notes(person_id);
`}),
		},
		// Rule 2: child rows point at real parent rows, and deleting
		// parents that cascades to children names the child table too.
		"cascade-delete": {
			files: with(map[string]string{"0002_clear_people.sql": "DELETE FROM people;\n"}),
			fail:  true, want: []string{"migrations: 0002_clear_people.sql:", "people", "notes"},
		},
		// Rule 2: generated rows satisfy CHECK (col IN (...)), as a column
		// constraint and as a table constraint, with odd spacing.
		"check-in": {
			files: map[string]string{
				"0001_tickets.sql": `CREATE TABLE tickets (
	id INTEGER PRIMARY KEY,
	status TEXT NOT NULL CHECK (status IN ('open','closed')),
	priority TEXT NOT NULL,
	CHECK(priority IN ( 'low' , 'high' ))
);
`,
				"0002_more.sql": "ALTER TABLE tickets ADD COLUMN note TEXT;\n",
			},
		},
		// Rule 2: virtual tables, their shadow tables and sqlite_sequence are
		// neither seeded nor required to hold rows.
		"virtual-and-autoincrement": {
			files: map[string]string{
				"0001_init.sql": base + `CREATE TABLE events (id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL);
CREATE VIRTUAL TABLE notes_fts USING fts5(body);
`,
				"0002_more.sql": "ALTER TABLE events ADD COLUMN at TEXT;\n",
			},
		},
		// Rule 2: a table that still has no rows after seeding fails, naming the table.
		"unseedable-table": {
			files: map[string]string{
				"0001_init.sql": "CREATE TABLE impossible (x TEXT NOT NULL CHECK (0));\n",
				"0002_more.sql": "CREATE TABLE other (y TEXT);\n",
			},
			fail: true, want: []string{"impossible", "Seed"},
		},
		// Rule 5: a destructive statement hidden among additive ones is still caught.
		"hidden-delete": {
			files: with(map[string]string{"0002_tidy.sql": `ALTER TABLE people ADD COLUMN phone TEXT;
CREATE INDEX people_name ON people(name);
DELETE FROM notes WHERE id IN (SELECT id FROM notes ORDER BY id LIMIT 1);
CREATE TABLE tags (id INTEGER PRIMARY KEY, label TEXT NOT NULL);
`}),
			fail: true, want: []string{"migrations: 0002_tidy.sql:", "notes"},
		},
		// Rule 4: ADD COLUMN NOT NULL without a default fails only on a database that holds rows.
		"not-null-without-default": {
			files: with(map[string]string{"0002_mood.sql": "ALTER TABLE notes ADD COLUMN mood TEXT NOT NULL;\n"}),
			fail:  true, want: []string{"0002_mood.sql", "fails on a database that holds rows"},
		},
		// Rules 2 and 4: Seed's rows come first, and a UNIQUE index over its duplicates fails.
		"unique-over-duplicates": {
			files: map[string]string{
				"0001_items.sql":  "CREATE TABLE items (id INTEGER PRIMARY KEY, code TEXT NOT NULL);\n",
				"0002_unique.sql": "CREATE UNIQUE INDEX items_code ON items(code);\n",
			},
			opts: func(t *testing.T, o *testkit.MigrationOptions) {
				o.Seed = func(t *testing.T, db *sql.DB, applied []string, next string) {
					if next != "0002_unique.sql" {
						return
					}
					if _, err := db.Exec(`INSERT INTO items(code) VALUES ('dup'), ('dup')`); err != nil {
						t.Fatalf("seed: %v", err)
					}
				}
			},
			fail: true, want: []string{"0002_unique.sql", "fails on a database that holds rows"},
		},
		// Rule 2: the app's own seeded rows are checked like generated ones.
		"seeded-row-deleted": {
			files: with(map[string]string{"0002_drop_seeded.sql": "DELETE FROM notes WHERE body = 'seeded-by-app';\n"}),
			opts: func(t *testing.T, o *testkit.MigrationOptions) {
				o.Seed = func(t *testing.T, db *sql.DB, applied []string, next string) {
					if next != "0002_drop_seeded.sql" {
						return
					}
					if _, err := db.Exec(`INSERT INTO people(id, email, name, created_at) VALUES (900, 'seed@example.org', 'Seed', '2026-01-01T00:00:00Z');
INSERT INTO notes(person_id, title, body) VALUES (900, 'kept', 'seeded-by-app');`); err != nil {
						t.Fatalf("seed: %v", err)
					}
				}
			},
			fail: true, want: []string{"migrations: 0002_drop_seeded.sql:", "notes"},
		},
		// Options: Seed is called once per checked migration with the
		// migrations already applied, on a database holding their schema.
		"seed-arguments": {
			files: with(map[string]string{
				"0002_a.sql": "ALTER TABLE notes ADD COLUMN a TEXT;\n",
				"0003_b.sql": "ALTER TABLE notes ADD COLUMN b TEXT;\n",
			}),
			opts: seedRecorder,
			after: func(t *testing.T) {
				want := []string{
					"0001_init.sql<-[]",
					"0002_a.sql<-[0001_init.sql]",
					"0003_b.sql<-[0001_init.sql 0002_a.sql]",
				}
				if !reflect.DeepEqual(seedCalls, want) {
					t.Errorf("seed calls %q, want %q", seedCalls, want)
				}
			},
		},
		// Options: From skips Seed and the check for earlier migrations, which still run.
		"seed-arguments-from": {
			files: with(map[string]string{
				"0002_a.sql": "ALTER TABLE notes ADD COLUMN a TEXT;\n",
				"0003_b.sql": "ALTER TABLE notes ADD COLUMN b TEXT;\n",
			}),
			opts: func(t *testing.T, o *testkit.MigrationOptions) {
				seedRecorder(t, o)
				o.From = "0003_b.sql"
			},
			after: func(t *testing.T) {
				want := []string{"0003_b.sql<-[0001_init.sql 0002_a.sql]"}
				if !reflect.DeepEqual(seedCalls, want) {
					t.Errorf("seed calls %q, want %q", seedCalls, want)
				}
			},
		},
		// Options: From skips an earlier destructive migration.
		"from-skips-earlier": {
			files: with(map[string]string{
				"0002_clear_notes.sql": "DELETE FROM notes;\n",
				"0003_more.sql":        "ALTER TABLE notes ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;\n",
			}),
			opts: func(t *testing.T, o *testkit.MigrationOptions) { o.From = "0003_more.sql" },
		},
		// Options: From still checks the migration it names.
		"from-checks-named": {
			files: with(map[string]string{
				"0002_clear_notes.sql": "DELETE FROM notes;\n",
				"0003_more.sql":        "ALTER TABLE notes ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;\n",
			}),
			opts: func(t *testing.T, o *testkit.MigrationOptions) { o.From = "0002_clear_notes.sql" },
			fail: true, want: []string{"migrations: 0002_clear_notes.sql:"},
		},
		// Options: From checks every migration after it, not just the one it names.
		"from-checks-later": {
			files: with(map[string]string{
				"0002_more.sql":        "ALTER TABLE notes ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;\n",
				"0003_clear_notes.sql": "DELETE FROM notes;\n",
			}),
			opts: func(t *testing.T, o *testkit.MigrationOptions) { o.From = "0002_more.sql" },
			fail: true, want: []string{"migrations: 0003_clear_notes.sql:"},
		},
		// Rule 6: a marker plus a confirmed decision line lets the loss pass.
		"marker-confirmed": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- destroys-data: notes are replaced by the new journal\nDROP TABLE notes;\n"}),
			decisions: "# Decisions\n\ndestroys-data: 0002_drop_notes.sql: notes are replaced by the new journal\n",
		},
		// Rule 6: a marker plus a provisional HARD decision line lets the loss pass.
		"marker-provisional-decision": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- destroys-data: notes are replaced by the new journal\nDROP TABLE notes;\n"}),
			decisions: "provisional: HARD: destroys-data: 0002_drop_notes.sql: notes are replaced by the new journal\n",
		},
		// Rule 6: a marker without any decisions file fails and says to add the provisional line.
		"marker-without-decision": {
			files: with(map[string]string{"0002_drop_notes.sql": "-- destroys-data: notes are replaced\nDROP TABLE notes;\n"}),
			fail:  true, want: []string{"migrations: 0002_drop_notes.sql:", "provisional: HARD:"},
		},
		// Rule 6: a decisions file that does not name the migration fails.
		"marker-decision-without-line": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- destroys-data: notes are replaced\nDROP TABLE notes;\n"}),
			decisions: "# Decisions\n\nNothing about migrations here.\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:", "provisional: HARD:"},
		},
		// Rule 6: a decision line naming a different migration does not count.
		"marker-decision-other-file": {
			files: with(map[string]string{
				"0002_drop_notes.sql": "-- destroys-data: notes are replaced\nDROP TABLE notes;\n",
			}),
			decisions: "destroys-data: 0003_drop_notes.sql: notes are replaced\ndestroys-data: 0002_drop_notes.sql.bak: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6: a decision line without the marker in the migration does not count.
		"decision-without-marker": {
			files:     with(map[string]string{"0002_drop_notes.sql": "DROP TABLE notes;\n"}),
			decisions: "destroys-data: 0002_drop_notes.sql: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6: a provisional marker inside the migration fails and points to the decisions log.
		"provisional-in-migration": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- provisional: HARD: destroys-data: notes are replaced\nDROP TABLE notes;\n"}),
			decisions: "provisional: HARD: destroys-data: 0002_drop_notes.sql: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:", "decisions"},
		},
		// Rule 6a: a marker with an empty reason does not count.
		"marker-empty-reason": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- destroys-data:\nDROP TABLE notes;\n"}),
			decisions: "destroys-data: 0002_drop_notes.sql: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6a: a marker whose reason is only spaces does not count.
		"marker-blank-reason": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- destroys-data:    \t\nDROP TABLE notes;\n"}),
			decisions: "destroys-data: 0002_drop_notes.sql: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6a: a marker on its own line inside a string literal does not count.
		"marker-in-string": {
			files:     with(map[string]string{"0002_drop_notes.sql": "CREATE TABLE memo (t TEXT);\nINSERT INTO memo VALUES ('\n-- destroys-data: smuggled in a string\n');\nDROP TABLE notes;\n"}),
			decisions: "destroys-data: 0002_drop_notes.sql: smuggled in a string\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6a: a marker after SQL on the same line does not count.
		"marker-after-sql": {
			files:     with(map[string]string{"0002_drop_notes.sql": "DROP TABLE notes; -- destroys-data: notes are replaced\n"}),
			decisions: "destroys-data: 0002_drop_notes.sql: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6a: a misspelt marker does not count.
		"marker-misspelt": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- destroy-data: notes are replaced\nDROP TABLE notes;\n"}),
			decisions: "destroys-data: 0002_drop_notes.sql: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6a: a marker with a different word order does not count.
		"marker-misspelt-space": {
			files:     with(map[string]string{"0002_drop_notes.sql": "-- destroys data: notes are replaced\nDROP TABLE notes;\n"}),
			decisions: "destroys-data: 0002_drop_notes.sql: notes are replaced\n",
			fail:      true, want: []string{"migrations: 0002_drop_notes.sql:"},
		},
		// Rule 6: a marker that loses nothing passes, with no decisions file needed.
		"marker-no-loss": {
			files: with(map[string]string{"0002_more.sql": "-- destroys-data: expected to drop notes, but did not\nALTER TABLE notes ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;\n"}),
		},
		// Rule 6: a marker on one migration does not cover the next one.
		"marker-does-not-carry": {
			files: with(map[string]string{
				"0002_drop_body.sql":   "-- destroys-data: bodies move to the journal\nALTER TABLE notes DROP COLUMN body;\n",
				"0003_clear_notes.sql": "DELETE FROM notes;\n",
			}),
			decisions: "destroys-data: 0002_drop_body.sql: bodies move to the journal\n",
			fail:      true, want: []string{"migrations: 0003_clear_notes.sql:"},
		},
	}
}

// seedRecorder sets a Seed that records its calls and checks that the
// database holds the schema of the applied migrations.
func seedRecorder(t *testing.T, o *testkit.MigrationOptions) {
	seedCalls = nil
	o.Seed = func(t *testing.T, db *sql.DB, applied []string, next string) {
		got := append([]string(nil), applied...)
		if !sort.StringsAreSorted(got) {
			t.Errorf("seed: applied %q is not in name order", got)
		}
		seedCalls = append(seedCalls, next+"<-"+strings.Join([]string{"[", strings.Join(got, " "), "]"}, ""))
		if len(applied) > 0 {
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'notes'`).Scan(&n); err != nil || n != 1 {
				t.Errorf("seed before %s: the notes table is missing (%d, %v)", next, n, err)
			}
		}
	}
}

// TestReviewerMigrationsChild runs one case; it does nothing unless the
// parent names a case.
func TestReviewerMigrationsChild(t *testing.T) {
	name := os.Getenv(reviewerCaseEnv)
	if name == "" {
		t.Skip("runs only as a child of TestReviewerMigrations")
	}
	c, ok := migCases()[name]
	if !ok {
		t.Fatalf("no case %q", name)
	}
	var o testkit.MigrationOptions
	if c.decisions != "" {
		p := filepath.Join(t.TempDir(), "_index.md")
		if err := os.WriteFile(p, []byte(c.decisions), 0o644); err != nil {
			t.Fatal(err)
		}
		o.Decisions = p
	}
	if c.opts != nil {
		c.opts(t, &o)
	}
	testkit.Migrations(t, mapFS(c.files), o)
	if c.after != nil {
		c.after(t)
	}
}

// TestReviewerMigrations checks each case's outcome against DESIGN.md guard 1.
func TestReviewerMigrations(t *testing.T) {
	if os.Getenv(reviewerCaseEnv) != "" {
		t.Skip("this is the child")
	}
	if testing.Short() {
		t.Skip("runs the test binary once per case")
	}
	for name, c := range migCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestReviewerMigrationsChild$", "-test.count=1", "-test.v")
			cmd.Env = append(os.Environ(), reviewerCaseEnv+"="+name)
			out, err := cmd.CombinedOutput()
			text := string(out)
			if strings.Contains(text, "--- SKIP: TestReviewerMigrationsChild") {
				t.Fatalf("the child skipped:\n%s", text)
			}
			if c.fail {
				if err == nil {
					t.Fatalf("the guard passed a case it must fail:\n%s", text)
				}
				if !strings.Contains(text, "--- FAIL: TestReviewerMigrationsChild") {
					t.Fatalf("the child did not fail as a test (crash?):\n%s", text)
				}
			} else if err != nil {
				t.Fatalf("the guard failed a case it must pass: %v\n%s", err, text)
			}
			for _, w := range c.want {
				if !strings.Contains(text, w) {
					t.Errorf("the output does not say %q:\n%s", w, text)
				}
			}
		})
	}
}
