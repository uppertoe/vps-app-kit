package main

// Reviewer tests for kitcompat, written from DESIGN-compat.md alone. Each
// test builds a throwaway git repository holding a tiny app whose store
// package embeds migrations/*.sql, runs sqlitex.Migrate, and has a test that
// inserts and selects named columns. Release 1 is committed as the base;
// release 2 is the working tree.

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const kitModule = "github.com/uppertoe/vps-app-kit"

// kitRoot is the kit checkout these tests run in (cmd/kitcompat/../..).
func kitRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "module "+kitModule) {
		t.Fatalf("%s is not the kit's root", root)
	}
	return root
}

// appGoMod builds the fixture's go.mod: the kit's own go and toolchain lines
// and requirements (so no network is needed), the kit itself, and a replace
// pointing at the local checkout.
func appGoMod(t *testing.T, root string) string {
	t.Helper()
	f, err := os.Open(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var head, reqs []string
	inBlock := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "go ") || strings.HasPrefix(line, "toolchain "):
			head = append(head, line)
		case line == "require (":
			inBlock = true
		case inBlock && line == ")":
			inBlock = false
		case inBlock && line != "":
			mod := strings.TrimSpace(strings.SplitN(line, "//", 2)[0])
			reqs = append(reqs, "\t"+mod+" // indirect")
		case strings.HasPrefix(line, "require "):
			mod := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(line, "require "), "//", 2)[0])
			reqs = append(reqs, "\t"+mod+" // indirect")
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("module example.org/app\n\n")
	for _, h := range head {
		b.WriteString(h + "\n")
	}
	b.WriteString("\nrequire " + kitModule + " v0.0.0\n\nrequire (\n")
	b.WriteString(strings.Join(reqs, "\n"))
	b.WriteString("\n)\n\nreplace " + kitModule + " => " + root + "\n")
	return b.String()
}

type app struct {
	t   *testing.T
	dir string
}

func newApp(t *testing.T) *app {
	t.Helper()
	root := kitRoot(t)
	a := &app{t: t, dir: t.TempDir()}
	a.git("init", "-q", "-b", "main")
	a.write("go.mod", appGoMod(t, root))
	sum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	a.write("go.sum", string(sum))
	return a
}

func (a *app) git(args ...string) string {
	a.t.Helper()
	full := append([]string{"-c", "user.name=Reviewer", "-c", "user.email=reviewer@example.org",
		"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = a.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		a.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (a *app) write(rel, content string) {
	a.t.Helper()
	p := filepath.Join(a.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		a.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) remove(rel string) {
	a.t.Helper()
	if err := os.RemoveAll(filepath.Join(a.dir, filepath.FromSlash(rel))); err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) commit(msg string) string {
	a.t.Helper()
	a.git("add", "-A")
	a.git("commit", "-q", "-m", msg)
	return a.git("rev-parse", "HEAD")
}

// The store package. Release-specific functions and tests are spliced in.
const storeHeader = `package store

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open opens the database and runs every migration.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	db, err := sqlitex.Open(path)
	if err != nil {
		return nil, err
	}
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := sqlitex.Migrate(ctx, db, sub); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
`

// Release 1: items(name, note); the code inserts and selects both columns.
const storeV1 = storeHeader + `
// Add records an item.
func Add(ctx context.Context, db *sql.DB, name, note string) error {
	_, err := db.ExecContext(ctx, "INSERT INTO items(name, note) VALUES (?, ?)", name, note)
	return err
}

// List returns name:note for every item.
func List(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT name, note FROM items ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n, o string
		if err := rows.Scan(&n, &o); err != nil {
			return nil, err
		}
		out = append(out, n+":"+o)
	}
	return out, rows.Err()
}
`

const storeTestV1 = `package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestReadsAndWrites(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := Add(ctx, db, "a", "b"); err != nil {
		t.Fatal(err)
	}
	got, err := List(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "a:b" {
		t.Fatalf("got %v", got)
	}
}
`

// Release 2 code after dropping note: inserts and selects only name. Its own
// tests pass on the new schema, so only the previous release's tests can
// show the break.
const storeV2NoNote = storeHeader + `
// Add records an item.
func Add(ctx context.Context, db *sql.DB, name string) error {
	_, err := db.ExecContext(ctx, "INSERT INTO items(name) VALUES (?)", name)
	return err
}
`

const storeTestV2NoNote = `package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestAdd(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := Add(ctx, db, "a"); err != nil {
		t.Fatal(err)
	}
}
`

const migInit = "CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL, note TEXT NOT NULL DEFAULT '');\n"

const defaultMigrations = "internal/store/migrations"

func composeMap(value string) string {
	return "services:\n  app:\n    image: example.org/app:1\n    labels:\n      vps-scaffold.deploy.migration: " + value + "\n"
}

func composeList(value string) string {
	return "services:\n  app:\n    image: example.org/app:1\n    labels:\n      - vps-scaffold.deploy.migration=" + value + "\n"
}

const composeNoLabel = "services:\n  app:\n    image: example.org/app:1\n    labels:\n      other.label: x\n"

// release1 writes and commits the first release under pkg (the folder that
// holds the store package; its migrations live in pkg/migrations).
func (a *app) release1(pkg, compose string) string {
	a.t.Helper()
	a.write(pkg+"/store.go", storeV1)
	a.write(pkg+"/store_test.go", storeTestV1)
	a.write(pkg+"/migrations/0001_init.sql", migInit)
	if compose != "" {
		a.write("deploy/apps/app/docker-compose.yml", compose)
	}
	return a.commit("release 1")
}

func mustCheck(t *testing.T, dir, base, migrations string) result {
	t.Helper()
	r, err := check(dir, base, migrations)
	if err != nil {
		t.Fatalf("check returned a setup error: %v", err)
	}
	return r
}

func wantPass(t *testing.T, r result, declaredValue string, checked bool) {
	t.Helper()
	if len(r.Problems) != 0 {
		t.Fatalf("want no problems, got %q", r.Problems)
	}
	if r.Declared != declaredValue {
		t.Errorf("Declared = %q, want %q", r.Declared, declaredValue)
	}
	if r.Checked != checked {
		t.Errorf("Checked = %v, want %v", r.Checked, checked)
	}
}

func wantProblem(t *testing.T, r result) {
	t.Helper()
	if len(r.Problems) == 0 {
		t.Fatalf("want a problem, got none (result %+v)", r)
	}
}

// Rule 7: an additive change (new column with a default, new table) keeps
// the previous release's reads and writes working, and its tests run.
func TestReviewerAdditiveMigrationPasses(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0002_add.sql",
		"ALTER TABLE items ADD COLUMN colour TEXT NOT NULL DEFAULT 'blue';\nCREATE TABLE tags (id INTEGER PRIMARY KEY, label TEXT NOT NULL);\n")
	a.commit("release 2")
	wantPass(t, mustCheck(t, a.dir, base, defaultMigrations), "compatible", true)
}

// Rule 7 failure: dropping a column the previous release selects breaks it,
// even though the new release's own code and tests no longer use it.
func TestReviewerDropColumnFails(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write("internal/store/store.go", storeV2NoNote)
	a.write("internal/store/store_test.go", storeTestV2NoNote)
	a.write(defaultMigrations+"/0002_drop.sql", "ALTER TABLE items DROP COLUMN note;\n")
	r := mustCheck(t, a.dir, base, defaultMigrations)
	wantProblem(t, r)
	if !r.Checked {
		t.Errorf("Checked = false; the previous release's tests should have run and failed")
	}
	if r.Declared != "compatible" {
		t.Errorf("Declared = %q, want compatible", r.Declared)
	}
}

// Rule 6: the same breaking change declared incompatible in this release (the
// base declared compatible, so the working tree's label is what counts)
// passes without running the previous release's tests.
func TestReviewerDropColumnDeclaredIncompatiblePasses(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write("internal/store/store.go", storeV2NoNote)
	a.write("internal/store/store_test.go", storeTestV2NoNote)
	a.write(defaultMigrations+"/0002_drop.sql", "ALTER TABLE items DROP COLUMN note;\n")
	a.write("deploy/apps/app/docker-compose.yml", composeMap("incompatible"))
	wantPass(t, mustCheck(t, a.dir, base, defaultMigrations), "incompatible", false)
}

// Rule 7 failure: renaming a column the previous release inserts into.
func TestReviewerRenameColumnFails(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0002_rename.sql", "ALTER TABLE items RENAME COLUMN note TO remark;\n")
	a.commit("release 2")
	r := mustCheck(t, a.dir, base, defaultMigrations)
	wantProblem(t, r)
	if !r.Checked {
		t.Errorf("Checked = false; want true")
	}
}

// Rule 7: ADD COLUMN NOT NULL with a default, which the old INSERT omits,
// still accepts the previous release's writes.
func TestReviewerNotNullWithDefaultPasses(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0002_kind.sql", "ALTER TABLE items ADD COLUMN kind TEXT NOT NULL DEFAULT 'plain';\n")
	wantPass(t, mustCheck(t, a.dir, base, defaultMigrations), "compatible", true)
}

// Rule 7 failure: a new table plus a trigger that refuses the previous
// release's INSERTs; nothing in the previous release's columns changes, so
// only running its tests can find this.
func TestReviewerTriggerRefusingOldInsertFails(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0002_owner.sql", `CREATE TABLE owners (id INTEGER PRIMARY KEY, email TEXT NOT NULL);
CREATE TRIGGER items_need_owner BEFORE INSERT ON items
BEGIN
	SELECT RAISE(ABORT, 'an item needs an owner');
END;
`)
	r := mustCheck(t, a.dir, base, defaultMigrations)
	wantProblem(t, r)
	if !r.Checked {
		t.Errorf("Checked = false; want true")
	}
}

// Rule 3: no migration since the base, even with code changes, is nothing
// to check.
func TestReviewerNoMigrationSinceBase(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write("internal/store/extra.go", "package store\n\n// Extra is new in release 2.\nconst Extra = 1\n")
	a.commit("release 2")
	r := mustCheck(t, a.dir, base, defaultMigrations)
	if len(r.Problems) != 0 || r.Checked {
		t.Fatalf("want a pass with Checked false, got %+v", r)
	}
}

// Rule 3, with the base as HEAD itself and the tree clean.
func TestReviewerBaseIsHead(t *testing.T) {
	a := newApp(t)
	a.release1("internal/store", composeMap("compatible"))
	r := mustCheck(t, a.dir, "HEAD", defaultMigrations)
	if len(r.Problems) != 0 || r.Checked {
		t.Fatalf("want a pass with Checked false, got %+v", r)
	}
}

// Rule 4: a migration merged at the base that is edited now.
func TestReviewerEditedOldMigration(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0001_init.sql", migInit+"CREATE INDEX items_name ON items(name);\n")
	r := mustCheck(t, a.dir, base, defaultMigrations)
	wantProblem(t, r)
	if r.Checked {
		t.Errorf("Checked = true; an edited migration should be refused before any tests run")
	}
}

// Rule 4: a byte-level edit that changes nothing visible (a trailing
// newline) is still an edit, since Migrate hashes the bytes.
func TestReviewerWhitespaceEditedOldMigration(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0001_init.sql", migInit+"\n")
	wantProblem(t, mustCheck(t, a.dir, base, defaultMigrations))
}

// Rule 4: a migration merged at the base that is missing now, alongside a
// new one so that the sets differ in both directions.
func TestReviewerRemovedOldMigration(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.remove(defaultMigrations + "/0001_init.sql")
	a.write(defaultMigrations+"/0002_init.sql", migInit)
	a.commit("release 2")
	r := mustCheck(t, a.dir, base, defaultMigrations)
	wantProblem(t, r)
	if r.Checked {
		t.Errorf("Checked = true; a removed migration should be refused before any tests run")
	}
}

// Rule 4: a migration renamed (same bytes, new name) is a removal.
func TestReviewerRenamedOldMigration(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.git("mv", defaultMigrations+"/0001_init.sql", defaultMigrations+"/0001_items.sql")
	wantProblem(t, mustCheck(t, a.dir, base, defaultMigrations))
}

// Rule 5: declared none while the app has migrations and adds one.
func TestReviewerNoneWithMigrations(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("none"))
	a.write(defaultMigrations+"/0002_add.sql", "ALTER TABLE items ADD COLUMN colour TEXT;\n")
	r := mustCheck(t, a.dir, base, defaultMigrations)
	wantProblem(t, r)
	if r.Declared != "none" {
		t.Errorf("Declared = %q, want none", r.Declared)
	}
	if r.Checked {
		t.Errorf("Checked = true; want false")
	}
}

// Rule 1: no label anywhere is incompatible, so a breaking change passes
// unchecked (the scaffold will hold rather than roll back).
func TestReviewerNoLabelIsIncompatible(t *testing.T) {
	for name, compose := range map[string]string{
		"no deploy folder":        "",
		"compose without a label": composeNoLabel,
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			base := a.release1("internal/store", compose)
			got, err := declared(a.dir)
			if err != nil {
				t.Fatalf("declared: %v", err)
			}
			if got != "incompatible" {
				t.Fatalf("declared = %q, want incompatible", got)
			}
			a.write(defaultMigrations+"/0002_drop.sql", "ALTER TABLE items DROP COLUMN note;\n")
			wantPass(t, mustCheck(t, a.dir, base, defaultMigrations), "incompatible", false)
		})
	}
}

// Rule 1: the label's accepted spellings.
func TestReviewerLabelForms(t *testing.T) {
	cases := map[string]struct {
		compose string
		want    string
	}{
		"map":                   {composeMap("compatible"), "compatible"},
		"map none":              {composeMap("none"), "none"},
		"map incompatible":      {composeMap("incompatible"), "incompatible"},
		"map double quoted":     {composeMap(`"compatible"`), "compatible"},
		"map single quoted":     {composeMap(`'incompatible'`), "incompatible"},
		"map quoted key":        {"services:\n  app:\n    labels:\n      \"vps-scaffold.deploy.migration\": \"none\"\n", "none"},
		"list":                  {composeList("compatible"), "compatible"},
		"list incompatible":     {composeList("incompatible"), "incompatible"},
		"list double quoted":    {"services:\n  app:\n    labels:\n      - \"vps-scaffold.deploy.migration=compatible\"\n", "compatible"},
		"list single quoted":    {"services:\n  app:\n    labels:\n      - 'vps-scaffold.deploy.migration=none'\n", "none"},
		"among other labels":    {"services:\n  app:\n    labels:\n      a.b: c\n      vps-scaffold.deploy.migration: compatible\n      d.e: f\n", "compatible"},
		"two services, same":    {"services:\n  app:\n    labels:\n      vps-scaffold.deploy.migration: compatible\n  worker:\n    labels:\n      - vps-scaffold.deploy.migration=compatible\n", "compatible"},
		"one of two services":   {"services:\n  db:\n    image: x\n  app:\n    labels:\n      vps-scaffold.deploy.migration: incompatible\n", "incompatible"},
		"labels after the rest": {"services:\n  app:\n    image: x\n    read_only: true\n    labels:\n      vps-scaffold.deploy.migration: none\n", "none"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			a.write("deploy/apps/app/docker-compose.yml", c.compose)
			got, err := declared(a.dir)
			if err != nil {
				t.Fatalf("declared: %v", err)
			}
			if got != c.want {
				t.Fatalf("declared = %q, want %q", got, c.want)
			}
		})
	}
}

// Rule 1: an unknown value is a setup error naming the file, from declared
// and from check alike.
func TestReviewerUnknownLabelValue(t *testing.T) {
	for name, compose := range map[string]string{
		"map":        composeMap("yes"),
		"list":       composeList("Compatible"),
		"empty":      composeMap(`""`),
		"misspelled": composeMap("compatable"),
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			base := a.release1("internal/store", compose)
			_, err := declared(a.dir)
			if err == nil {
				t.Fatal("declared: want a setup error for an unknown value")
			}
			if !strings.Contains(err.Error(), "docker-compose.yml") {
				t.Errorf("declared error %q does not name the file", err)
			}
			a.write(defaultMigrations+"/0002_add.sql", "ALTER TABLE items ADD COLUMN colour TEXT;\n")
			if _, err := check(a.dir, base, defaultMigrations); err == nil {
				t.Fatal("check: want a setup error for an unknown value")
			}
		})
	}
}

// Rule 1: services that disagree are a setup error, within one file or
// across two apps.
func TestReviewerConflictingLabels(t *testing.T) {
	t.Run("one file", func(t *testing.T) {
		a := newApp(t)
		a.write("deploy/apps/app/docker-compose.yml",
			"services:\n  app:\n    labels:\n      vps-scaffold.deploy.migration: compatible\n  worker:\n    labels:\n      - vps-scaffold.deploy.migration=incompatible\n")
		if _, err := declared(a.dir); err == nil {
			t.Fatal("want a setup error for two services with different values")
		}
	})
	t.Run("two apps", func(t *testing.T) {
		a := newApp(t)
		base := a.release1("internal/store", composeMap("compatible"))
		a.write("deploy/apps/worker/docker-compose.yml", composeMap("none"))
		if _, err := declared(a.dir); err == nil {
			t.Fatal("declared: want a setup error for two apps with different values")
		}
		a.write(defaultMigrations+"/0002_add.sql", "ALTER TABLE items ADD COLUMN colour TEXT;\n")
		if _, err := check(a.dir, base, defaultMigrations); err == nil {
			t.Fatal("check: want a setup error for two apps with different values")
		}
	})
}

// Step 2: a base ref that does not exist is a setup error, not a pass.
func TestReviewerMissingBaseRef(t *testing.T) {
	a := newApp(t)
	a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0002_add.sql", "ALTER TABLE items ADD COLUMN colour TEXT;\n")
	for _, ref := range []string{"origin/main", "no-such-branch", "0123456789abcdef0123456789abcdef01234567", ""} {
		t.Run(fmt.Sprintf("%q", ref), func(t *testing.T) {
			if _, err := check(a.dir, ref, defaultMigrations); err == nil {
				t.Fatalf("want a setup error for base %q", ref)
			}
		})
	}
}

// Step 2: the app's own working tree is never touched, whether the check
// passes or fails.
func TestReviewerWorkingTreeUnchanged(t *testing.T) {
	cases := map[string]string{
		"passes": "ALTER TABLE items ADD COLUMN colour TEXT NOT NULL DEFAULT 'blue';\n",
		"fails":  "ALTER TABLE items DROP COLUMN note;\n",
	}
	for name, mig := range cases {
		t.Run(name, func(t *testing.T) {
			a := newApp(t)
			base := a.release1("internal/store", composeMap("compatible"))
			a.write(defaultMigrations+"/0002_change.sql", mig)
			a.write("internal/store/store.go", storeV1+"\n// Release 2 edits this file without committing.\n")
			statusBefore := a.git("status", "--porcelain=v1", "--ignored", "--untracked-files=all")
			headBefore := a.git("rev-parse", "HEAD")
			stashBefore := a.git("stash", "list")
			filesBefore := snapshot(t, a.dir)

			r := mustCheck(t, a.dir, base, defaultMigrations)
			if name == "passes" && len(r.Problems) != 0 {
				t.Fatalf("want a pass, got %q", r.Problems)
			}
			if name == "fails" && len(r.Problems) == 0 {
				t.Fatalf("want a problem, got none")
			}

			if got := a.git("status", "--porcelain=v1", "--ignored", "--untracked-files=all"); got != statusBefore {
				t.Errorf("git status changed:\nbefore:\n%s\nafter:\n%s", statusBefore, got)
			}
			if got := a.git("rev-parse", "HEAD"); got != headBefore {
				t.Errorf("HEAD moved from %s to %s", headBefore, got)
			}
			if got := a.git("stash", "list"); got != stashBefore {
				t.Errorf("stash list changed: %q", got)
			}
			if got := snapshot(t, a.dir); got != filesBefore {
				t.Errorf("files under the app changed:\nbefore:\n%s\nafter:\n%s", filesBefore, got)
			}
		})
	}
}

// snapshot lists every file outside .git with its size, mode and content.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() && rel == ".git" {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %v %d", rel, info.Mode(), info.Size())
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			line += " " + fmt.Sprintf("%x", b)
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// Rule 3: a base without a migrations folder has nothing to check, even
// when this release adds the store and its first migration.
func TestReviewerBaseWithoutMigrations(t *testing.T) {
	a := newApp(t)
	a.write("main.go", "package main\n\nfunc main() {}\n")
	a.write("deploy/apps/app/docker-compose.yml", composeMap("compatible"))
	base := a.commit("release 1")
	a.write("internal/store/store.go", storeV1)
	a.write("internal/store/store_test.go", storeTestV1)
	a.write(defaultMigrations+"/0001_init.sql", migInit)
	r := mustCheck(t, a.dir, base, defaultMigrations)
	if len(r.Problems) != 0 || r.Checked {
		t.Fatalf("want a pass with Checked false, got %+v", r)
	}
}

// -migrations: a folder other than the default is honoured; a breaking
// change there is found, and the default folder's absence is not read as
// "nothing to check".
func TestReviewerCustomMigrationsFolder(t *testing.T) {
	a := newApp(t)
	base := a.release1("db", composeMap("compatible"))
	a.write("db/migrations/0002_drop.sql", "ALTER TABLE items DROP COLUMN note;\n")
	r := mustCheck(t, a.dir, base, "db/migrations")
	wantProblem(t, r)
	if !r.Checked {
		t.Errorf("Checked = false; want true")
	}
}

// Rule 7: the previous release's tests run with GOFLAGS cleared of
// -mod=vendor and GOWORK=off, so neither leaks in from the caller.
func TestReviewerCallerGoEnvIgnored(t *testing.T) {
	a := newApp(t)
	base := a.release1("internal/store", composeMap("compatible"))
	a.write(defaultMigrations+"/0002_add.sql", "ALTER TABLE items ADD COLUMN colour TEXT;\n")
	t.Setenv("GOFLAGS", "-mod=vendor")
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "missing", "go.work"))
	wantPass(t, mustCheck(t, a.dir, base, defaultMigrations), "compatible", true)
}

// Rule 7: a previous release that does not build is a failure, not a pass.
// The new migration is harmless; the base carries a test file that does not
// compile, so only a real build of the previous release notices.
func TestReviewerPreviousReleaseDoesNotBuild(t *testing.T) {
	a := newApp(t)
	a.write("internal/store/store.go", storeV1)
	a.write("internal/store/store_test.go", storeTestV1)
	a.write("internal/store/broken_test.go", "package store\n\nvar _ = undefinedThing\n")
	a.write(defaultMigrations+"/0001_init.sql", migInit)
	a.write("deploy/apps/app/docker-compose.yml", composeMap("compatible"))
	base := a.commit("release 1, which does not build its tests")
	a.remove("internal/store/broken_test.go")
	a.write(defaultMigrations+"/0002_add.sql", "ALTER TABLE items ADD COLUMN colour TEXT;\n")
	r := mustCheck(t, a.dir, base, defaultMigrations)
	wantProblem(t, r)
}
