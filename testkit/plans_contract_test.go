package testkit_test

// Contract tests for testkit.Plans and CheckPlans, written from the
// contract before the code. A scan of a growing table fails; a scan that can
// stop early at a LIMIT, or a sort after a search, warns; a scan declared
// with a reason is reported as declared, for its own statement only; and a
// small table or the kit's own tables produce nothing. No argument value
// ever reaches a finding or an error, and checking never changes the
// database.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/seed"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/testkit"
)

const bigRows = 1500 // over the default GrowingRows of 1000

type planDB struct {
	t  *testing.T
	db *sql.DB
	p  *testkit.Plans
}

// newPlanDB makes a database with a growing table (big), a small table
// (small) and a large kit table (kit_jobs), recorded through Plans. The
// set-up statements are forgotten with Reset.
func newPlanDB(t *testing.T, wrap func(p *testkit.Plans) func(driver.Driver) driver.Driver) *planDB {
	t.Helper()
	p := new(testkit.Plans)
	w := p.Wrap
	if wrap != nil {
		w = wrap(p)
	}
	db, err := sqlitex.OpenWith(filepath.Join(t.TempDir(), "plans.db"), w)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		`CREATE TABLE big (id INTEGER PRIMARY KEY, owner TEXT NOT NULL, body TEXT NOT NULL, n INTEGER NOT NULL)`,
		`CREATE TABLE small (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE kit_jobs (id INTEGER PRIMARY KEY, x INTEGER NOT NULL)`,
	} {
		mustExec(t, db, q)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < bigRows; i++ {
		if _, err := tx.Exec(`INSERT INTO big (owner, body, n) VALUES (?, ?, ?)`, fmt.Sprintf("person%d@example.org", i%50+1), "body", i); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO kit_jobs (x) VALUES (?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		if _, err := tx.Exec(`INSERT INTO small (name) VALUES (?)`, fmt.Sprint("s", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	p.Reset()
	return &planDB{t: t, db: db, p: p}
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// query runs q and reads every row, as the app would.
func (d *planDB) query(q string, args ...any) {
	d.t.Helper()
	rows, err := d.db.Query(q, args...)
	if err != nil {
		d.t.Fatalf("%s: %v", q, err)
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		d.t.Fatal(err)
	}
	rows.Close()
}

func (d *planDB) check(o testkit.PlanOptions) []testkit.PlanFinding {
	d.t.Helper()
	f, err := testkit.CheckPlans(context.Background(), d.db, d.p, o)
	if err != nil {
		d.t.Fatalf("CheckPlans: %v", err)
	}
	return f
}

func levels(fs []testkit.PlanFinding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Level+":"+f.Table)
	}
	return strings.Join(out, ",")
}

// one runs a single statement on a fresh database and returns its findings.
func one(t *testing.T, prep []string, q string, args ...any) []testkit.PlanFinding {
	t.Helper()
	d := newPlanDB(t, nil)
	for _, s := range prep {
		mustExec(t, d.db, s)
	}
	d.p.Reset()
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(stripComment(q))), "SELECT") || strings.HasPrefix(strings.TrimSpace(q), "WITH") {
		d.query(q, args...)
	} else {
		mustExec(t, d.db, q, args...)
	}
	return d.check(testkit.PlanOptions{})
}

func stripComment(q string) string {
	q = strings.TrimSpace(q)
	if strings.HasPrefix(q, "/*") {
		if i := strings.Index(q, "*/"); i >= 0 {
			return q[i+2:]
		}
	}
	return q
}

const ownerIndex = `CREATE INDEX big_owner ON big(owner)`

func TestPlanRules(t *testing.T) {
	cases := []struct {
		name string
		prep []string
		q    string
		args []any
		want string // the findings' level:table, in order; "" for none
	}{
		{"a full scan of a growing table", nil, `SELECT body FROM big WHERE owner = ?`, []any{"person1@example.org"}, "fail:big"},
		{"a full scan with an alias", nil, `SELECT b.body FROM big AS b WHERE b.owner = ?`, []any{"person1@example.org"}, "fail:big"},
		{"a count of a growing table", nil, `SELECT count(*) FROM big`, nil, "fail:big"},
		{"a full index scan of a growing table", []string{ownerIndex}, `SELECT owner FROM big ORDER BY owner`, nil, "fail:big"},
		{"a search by rowid", nil, `SELECT body FROM big WHERE id = ?`, []any{7}, ""},
		{"a search through an index", []string{ownerIndex}, `SELECT body FROM big WHERE owner = ?`, []any{"person1@example.org"}, ""},
		{"a covered search", []string{ownerIndex}, `SELECT owner FROM big WHERE owner = ?`, []any{"person1@example.org"}, ""},
		{"a scan that stops at a LIMIT", nil, `SELECT body FROM big LIMIT ?`, []any{50}, "warn:big"},
		{"newest first with a LIMIT, as a list", nil, `SELECT id, body FROM big ORDER BY id DESC LIMIT ?`, []any{50}, "warn:big"},
		{"a LIMIT behind a sort on an unindexed column", nil, `SELECT body FROM big ORDER BY n LIMIT ?`, []any{50}, "fail:big"},
		{"a sort after a search", []string{ownerIndex}, `SELECT body FROM big WHERE owner = ? ORDER BY n`, []any{"person1@example.org"}, "warn:big"},
		{"a scan of a small table", nil, `SELECT name FROM small WHERE name = ?`, []any{"s1"}, ""},
		{"a sort of a small table", nil, `SELECT name FROM small ORDER BY name`, nil, ""},
		{"the kit's own table", nil, `SELECT x FROM kit_jobs WHERE x = ?`, []any{3}, ""},
		{"a constant row", nil, `SELECT 1`, nil, ""},
		{"a CTE over constants", nil, `WITH c(x) AS (SELECT 1) SELECT x FROM c`, nil, ""},
		{"an UPDATE that scans", nil, `UPDATE big SET body = body WHERE n = ?`, []any{-1}, "fail:big"},
		{"a DELETE that scans", nil, `DELETE FROM big WHERE n = ?`, []any{-1}, "fail:big"},
		{"an UPDATE by rowid", nil, `UPDATE big SET body = body WHERE id = ?`, []any{3}, ""},
		{"an INSERT … SELECT that scans", nil, `INSERT INTO small (name) SELECT body FROM big WHERE n = ?`, []any{-1}, "fail:big"},
		{"a plain INSERT", nil, `INSERT INTO big (owner, body, n) VALUES (?, ?, ?)`, []any{"a@example.org", "b", -5}, ""},
		// Aliases in a comma join: SQLite prints "SCAN b", and b must still
		// be known as big.
		{"a comma join, the growing table second", nil, `SELECT s.name FROM small s, big b WHERE b.n = ? AND s.id = 1`, []any{5}, "fail:big"},
		{"a comma join, the small table unaliased", nil, `SELECT b.body FROM small, big b WHERE b.n = ?`, []any{5}, "fail:big"},
		{"a JOIN with aliases", nil, `SELECT b.body FROM small s JOIN big b ON b.n = s.id WHERE s.name = ?`, []any{"s1"}, "fail:big"},
		// A LIMIT counts only at the statement's own level, outside strings.
		{"LIMIT inside a string literal", nil, `SELECT body FROM big WHERE body <> 'no limit here'`, nil, "fail:big"},
		{"LIMIT only in an IN subquery", nil, `SELECT body FROM big WHERE n IN (SELECT id FROM small ORDER BY id LIMIT 5)`, nil, "fail:big"},
		{"LIMIT only in a scalar subquery", nil, `SELECT body FROM big WHERE body > (SELECT name FROM small LIMIT 1)`, nil, "fail:big"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := levels(one(t, c.prep, c.q, c.args...))
			if got != c.want {
				t.Errorf("findings %q, want %q", got, c.want)
			}
		})
	}
}

func TestFindingContents(t *testing.T) {
	fs := one(t, nil, `SELECT   body
		FROM big   WHERE owner = ?`, "person1@example.org")
	if len(fs) != 1 {
		t.Fatalf("findings %v", fs)
	}
	f := fs[0]
	if f.Level != "fail" || f.Table != "big" {
		t.Errorf("finding %+v", f)
	}
	if !strings.Contains(f.Detail, "SCAN big") {
		t.Errorf("Detail %q, want the EXPLAIN QUERY PLAN line", f.Detail)
	}
	if f.SQL != "SELECT body FROM big WHERE owner = ?" {
		t.Errorf("SQL %q, want the statement with its whitespace collapsed", f.SQL)
	}
	for _, want := range []string{"big", "1500", "add an index in a migration, add a LIMIT, or declare the scan with a scan: comment and a reason"} {
		if !strings.Contains(f.Reason, want) {
			t.Errorf("Reason %q does not contain %q", f.Reason, want)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(f.Reason), ".") || strings.Count(strings.TrimSuffix(strings.TrimSpace(f.Reason), "."), ". ") > 0 {
		t.Errorf("Reason %q is not one full sentence", f.Reason)
	}
}

// An index added between two checks turns a fail into nothing: the plan is
// read at check time, from the database as it is then.
func TestIndexAddedBetweenChecks(t *testing.T) {
	d := newPlanDB(t, nil)
	d.query(`SELECT body FROM big WHERE owner = ?`, "person1@example.org")
	if got := levels(d.check(testkit.PlanOptions{})); got != "fail:big" {
		t.Fatalf("before the index: %q", got)
	}
	mustExec(t, d.db, ownerIndex)
	if got := levels(d.check(testkit.PlanOptions{})); got != "" {
		t.Errorf("after the index: %q, want nothing", got)
	}
}

func TestGrowingRows(t *testing.T) {
	d := newPlanDB(t, nil)
	d.query(`SELECT body FROM big WHERE owner = ?`, "person1@example.org")
	if got := levels(d.check(testkit.PlanOptions{GrowingRows: bigRows + 1})); got != "" {
		t.Errorf("GrowingRows %d over a %d-row table: %q, want nothing", bigRows+1, bigRows, got)
	}
	if got := levels(d.check(testkit.PlanOptions{GrowingRows: bigRows})); got != "fail:big" {
		t.Errorf("GrowingRows equal to the row count: %q, want a fail", got)
	}
	if got := levels(d.check(testkit.PlanOptions{GrowingRows: 0})); got != "fail:big" {
		t.Errorf("GrowingRows 0 (the default 1000): %q, want a fail", got)
	}
}

func TestDeclaredScans(t *testing.T) {
	for _, q := range []string{
		`/* scan: the admin page counts every note */ SELECT count(*) FROM big`,
		"SELECT count(*) FROM big -- scan: the nightly report reads every row\n",
		`SELECT count(*) /* scan: counted once a day */ FROM big`,
	} {
		t.Run(q, func(t *testing.T) {
			fs := one(t, nil, q)
			if len(fs) != 1 || fs[0].Level != "declared" || fs[0].Table != "big" {
				t.Fatalf("findings %+v, want one declared finding on big", fs)
			}
			r := fs[0].Reason
			if !strings.HasPrefix(r, "declared: ") || !strings.Contains(r, "big") || !strings.Contains(r, "1500") {
				t.Errorf("Reason %q, want \"declared: <reason> (big, 1500 rows)\"", r)
			}
			if fs[0].SQL == "" {
				t.Errorf("a declared finding has no SQL")
			}
		})
	}
	for _, q := range []string{
		`/* scan: */ SELECT count(*) FROM big`,
		`/* scan:    */ SELECT count(*) FROM big`,
		"SELECT count(*) FROM big -- scan:\n",
	} {
		t.Run("empty "+q, func(t *testing.T) {
			fs := one(t, nil, q)
			if len(fs) != 1 || fs[0].Level != "fail" {
				t.Fatalf("findings %+v, want one fail", fs)
			}
			if !strings.Contains(fs[0].Reason, "a scan: comment needs a reason") {
				t.Errorf("Reason %q", fs[0].Reason)
			}
		})
	}
	// A comment that is not a scan declaration declares nothing.
	if got := levels(one(t, nil, `/* the admin count */ SELECT count(*) FROM big`)); got != "fail:big" {
		t.Errorf("an ordinary comment: %q, want a fail", got)
	}
	// A string literal that looks like a declaration declares nothing.
	if got := levels(one(t, nil, `SELECT body FROM big WHERE body = '/* scan: sneaky */'`)); got != "fail:big" {
		t.Errorf("a declaration inside a string literal: %q, want a fail", got)
	}
}

// A declaration covers its own statement only.
func TestDeclarationCoversOnlyItsStatement(t *testing.T) {
	d := newPlanDB(t, nil)
	d.query(`/* scan: the admin page counts every note */ SELECT count(*) FROM big`)
	d.query(`SELECT body FROM big WHERE n = ?`, 5)
	fs := d.check(testkit.PlanOptions{})
	fails := 0
	for _, f := range fs {
		if f.Level == "fail" {
			fails++
			if strings.Contains(f.SQL, "scan:") {
				t.Errorf("the declared statement failed: %+v", f)
			}
		}
	}
	if fails != 1 || levels(fs) != "fail:big,declared:big" {
		t.Errorf("findings %q, want exactly one fail (the undeclared scan) then the declared one", levels(fs))
	}
}

func TestFindingsAreSorted(t *testing.T) {
	d := newPlanDB(t, nil)
	mustExec(t, d.db, `CREATE TABLE aaa (id INTEGER PRIMARY KEY, v INTEGER NOT NULL)`)
	mustExec(t, d.db, `INSERT INTO aaa (v) SELECT n FROM big`)
	d.p.Reset()
	d.query(`/* scan: reviewed */ SELECT count(*) FROM aaa`)
	d.query(`SELECT body FROM big LIMIT ?`, 3)
	d.query(`SELECT v FROM aaa LIMIT ?`, 3)
	d.query(`SELECT body FROM big WHERE n = ?`, 1)
	d.query(`SELECT v FROM aaa WHERE v = ?`, 1)
	d.query(`SELECT body FROM big WHERE owner = ?`, "x")
	fs := d.check(testkit.PlanOptions{})
	rank := map[string]int{"fail": 0, "warn": 1, "declared": 2}
	ok := sort.SliceIsSorted(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if rank[a.Level] != rank[b.Level] {
			return rank[a.Level] < rank[b.Level]
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		return a.SQL < b.SQL
	})
	if !ok || len(fs) != 6 {
		t.Errorf("findings are not sorted fail, warn, declared, then table, then SQL: %q", levels(fs))
	}
}

// No argument value or string literal reaches a finding or an error.
func TestNoValuesInFindingsOrErrors(t *testing.T) {
	d := newPlanDB(t, nil)
	d.query(`SELECT body FROM big WHERE owner = 'canary-literal-77' OR body = ?`, "canary-argument-88")
	fs := d.check(testkit.PlanOptions{})
	if len(fs) == 0 {
		t.Fatal("no finding for a scan")
	}
	// SQLite reads an unknown double-quoted identifier as a string.
	d.query(`SELECT body FROM big WHERE owner = "canary-double-quoted-66"`)
	fs = d.check(testkit.PlanOptions{})
	for _, f := range fs {
		all := fmt.Sprintf("%+v", f)
		if strings.Contains(all, "canary") {
			t.Errorf("a finding carries a value: %s", all)
		}
		if !strings.Contains(f.SQL, "'?'") && !strings.Contains(f.SQL, "?") {
			t.Errorf("SQL %q lost its placeholders", f.SQL)
		}
	}

	// An EXPLAIN that fails names the statement and nothing else.
	mustExec(t, d.db, `CREATE TABLE doomed (id INTEGER PRIMARY KEY, body TEXT)`)
	d.p.Reset()
	d.query(`SELECT id FROM doomed WHERE body = 'canary-literal-99' AND id > ?`, "canary-argument-100")
	mustExec(t, d.db, `DROP TABLE doomed`)
	_, err := testkit.CheckPlans(context.Background(), d.db, d.p, testkit.PlanOptions{})
	if err == nil {
		t.Fatal("CheckPlans returned no error for a statement whose table is gone")
	}
	if strings.Contains(err.Error(), "canary") {
		t.Errorf("the error carries a value: %v", err)
	}
	if !strings.Contains(err.Error(), "doomed") {
		t.Errorf("the error does not name the statement: %v", err)
	}
}

func TestStatementsRecorded(t *testing.T) {
	d := newPlanDB(t, nil)
	if n := d.p.Statements(); n != 0 {
		t.Errorf("Statements() %d after Reset", n)
	}
	for i := 0; i < 5; i++ {
		d.query(`SELECT body FROM big WHERE id = ?`, i)
	}
	st, err := d.db.Prepare(`SELECT name FROM small WHERE id = ?`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		var s string
		st.QueryRow(i + 1).Scan(&s)
	}
	st.Close()
	tx, err := d.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	tx.Exec(`SAVEPOINT a`)
	tx.Exec(`RELEASE SAVEPOINT a`)
	tx.Commit()
	tx, _ = d.db.Begin()
	tx.Rollback()
	d.db.Exec(`PRAGMA foreign_keys`)
	if n := d.p.Statements(); n != 2 {
		t.Errorf("Statements() %d, want 2 (one direct, one prepared; no BEGIN, COMMIT, ROLLBACK, SAVEPOINT or PRAGMA)", n)
	}
	d.p.Reset()
	if n := d.p.Statements(); n != 0 {
		t.Errorf("Statements() %d after Reset", n)
	}
}

// Plans and Queries compose in either order, and both still work.
func TestComposesWithQueries(t *testing.T) {
	for _, order := range []string{"plans outside", "queries outside"} {
		t.Run(order, func(t *testing.T) {
			q := new(testkit.Queries)
			d := newPlanDB(t, func(p *testkit.Plans) func(driver.Driver) driver.Driver {
				return func(dr driver.Driver) driver.Driver {
					if order == "plans outside" {
						return p.Wrap(q.Wrap(dr))
					}
					return q.Wrap(p.Wrap(dr))
				}
			})
			before := q.Count()
			d.query(`SELECT body FROM big WHERE owner = ?`, "person1@example.org")
			if q.Count()-before != 1 {
				t.Errorf("Queries counted %d statements, want 1", q.Count()-before)
			}
			if d.p.Statements() != 1 {
				t.Errorf("Plans recorded %d statements, want 1", d.p.Statements())
			}
			if got := levels(d.check(testkit.PlanOptions{})); got != "fail:big" {
				t.Errorf("findings %q", got)
			}
		})
	}
}

// Checking never changes the database: its rows and its schema are the same
// afterwards.
func TestCheckChangesNothing(t *testing.T) {
	d := newPlanDB(t, nil)
	d.query(`SELECT body FROM big WHERE owner = ?`, "x")
	mustExec(t, d.db, `UPDATE big SET body = body WHERE n = ?`, -1)
	mustExec(t, d.db, `INSERT INTO small (name) SELECT body FROM big WHERE n = ?`, -1)
	snapshot := func() string {
		ctx := context.Background()
		c, err := seed.Checksum(ctx, d.db, "big", "small", "kit_jobs")
		if err != nil {
			t.Fatal(err)
		}
		var schema string
		rows, err := d.db.Query(`SELECT type || ' ' || name || ' ' || coalesce(sql, '') FROM sqlite_master ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			rows.Scan(&s)
			schema += s + "\n"
		}
		rows.Close()
		return c + "\n" + schema
	}
	before := snapshot()
	d.check(testkit.PlanOptions{})
	d.check(testkit.PlanOptions{})
	if after := snapshot(); after != before {
		t.Errorf("CheckPlans changed the database:\nbefore %s\nafter  %s", before, after)
	}
}

func TestMainQualifiedPlanTargets(t *testing.T) {
	cases := []struct {
		name  string
		setup []string
		query string
		want  string
	}{
		{"guard on a known kit table", nil, "SELECT id FROM main.big WHERE id = 1 AND EXISTS (SELECT 1 FROM main.kit_jobs WHERE id = 1)", ""},
		{"qualified user table scan", nil, "SELECT body FROM main.big WHERE n = 1", "fail:big"},
		{"schema spelling and indexed lookup", nil, "SELECT body FROM MaIn.big WHERE id = 1", ""},
		{"temp shadow has fewer rows", []string{"CREATE TEMP TABLE big(n INTEGER, body TEXT)"}, "SELECT body FROM main.big WHERE n = 1", "fail:big"},
		{"attached target", []string{"ATTACH ':memory:' AS other", "CREATE TABLE other.kit_jobs(id INTEGER)"}, "SELECT id FROM other.kit_jobs", "fail:other.kit_jobs"},
		{"literal dotted name", []string{`CREATE TABLE "main.kit_jobs" AS SELECT * FROM big`}, `SELECT n FROM "main.kit_jobs" WHERE n = 1`, "fail:main.kit_jobs"},
		{"quoted dotted alias beside real qualifier", nil, `SELECT n FROM big AS "main.kit_jobs" WHERE n = 1 AND EXISTS (SELECT 1 FROM main.kit_jobs WHERE id = 1)`, "fail:main.kit_jobs"},
		{"dotted alias and source-like text", nil, `SELECT n FROM big AS [main.kit_jobs] WHERE body != 'FROM main.kit_jobs' /* FROM main.kit_jobs */`, "fail:main.kit_jobs"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := levels(one(t, c.setup, c.query)); got != c.want {
				t.Errorf("findings %q, want %q", got, c.want)
			}
		})
	}
}
