package ownership

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// vctx is a context as the router builds it: the identity, and the verified
// team beside it.
func vctx(id gateway.Identity) context.Context {
	return verified.Mark(gateway.WithIdentity(context.Background(), id), id.Tenant)
}

func handle(t *testing.T, p *Policy, id gateway.Identity) *Team {
	t.Helper()
	w, err := p.Team(vctx(id))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func bodies(t *testing.T, w *Team, query string, args ...any) []string {
	t.Helper()
	rows, err := w.Rows(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func same(a []string, b ...string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

// Every route to another team's row that stays inside the handle
// returns nothing of it.
func TestTeamReadsReachOnlyTheTeam(t *testing.T) {
	p, _ := tenantSetup(t)
	w := handle(t, p, ownerA)
	for _, c := range []struct {
		name, query string
		want        []string
	}{
		{"by id", `SELECT body FROM requests WHERE id = 3`, nil},
		{"listing", `SELECT body FROM requests`, []string{"r1", "r2"}},
		{"upper case", `SELECT body FROM REQUESTS`, []string{"r1", "r2"}},
		{"quoted", `SELECT body FROM "requests"`, []string{"r1", "r2"}},
		{"bracketed", `SELECT body FROM [requests]`, []string{"r1", "r2"}},
		{"alias", `SELECT r.body FROM requests AS r`, []string{"r1", "r2"}},
		{"qualified column", `SELECT requests.body FROM requests`, []string{"r1", "r2"}},
		{"join", `SELECT r.body FROM requests r JOIN requests s ON s.id = 3 OR 1 = 1`, []string{"r1", "r1", "r2", "r2"}},
		{"join to another table", `SELECT x.body FROM requests r JOIN resources x ON 1 = 1 WHERE r.id = 1`, []string{"a", "baseline"}},
		{"subquery", `SELECT body FROM requests WHERE id IN (SELECT id FROM requests UNION ALL SELECT 3)`, []string{"r1", "r2"}},
		{"scalar subquery", `SELECT COALESCE((SELECT body FROM requests WHERE id = 3), 'none')`, []string{"none"}},
		{"union", `SELECT body FROM requests UNION SELECT body FROM resources`, []string{"a", "baseline", "r1", "r2"}},
		{"exists", `SELECT body FROM resources WHERE EXISTS (SELECT 1 FROM requests WHERE id = 3)`, nil},
		{"a string that names the table", `SELECT 'FROM main.requests'`, []string{"FROM main.requests"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := bodies(t, w, c.query)
			if !same(got, c.want...) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
	// The other team sees its own, and the baseline.
	if got := bodies(t, handle(t, p, adminB), `SELECT body FROM resources`); !same(got, "b", "baseline") {
		t.Fatalf("team b read %v", got)
	}
}

func TestTeamRefusesWhatItCannotScope(t *testing.T) {
	p, _ := tenantSetup(t)
	w := handle(t, p, ownerA)
	ctx := context.Background()
	for name, query := range map[string]string{
		"main schema":         `SELECT body FROM main.requests`,
		"main quoted":         `SELECT body FROM "main"."requests"`,
		"temp schema":         `SELECT body FROM temp.requests`,
		"comment hides tail":  "SELECT body FROM requests -- and the rest",
		"block comment":       `SELECT body /* x */ FROM requests`,
		"two statements":      `SELECT body FROM requests; DELETE FROM requests`,
		"a delete":            `DELETE FROM requests`,
		"an update":           `UPDATE requests SET body = 'x'`,
		"a with clause":       `WITH requests AS (SELECT 1) SELECT * FROM requests`,
		"pragma":              `SELECT * FROM pragma_table_info('requests')`,
		"pragma statement":    `PRAGMA table_info(requests)`,
		"the catalogue":       `SELECT sql FROM sqlite_schema`,
		"attach":              `SELECT 1 FROM requests WHERE 1 IN (ATTACH)`,
		"numbered parameter":  `SELECT body FROM requests WHERE id = ?1`,
		"named parameter":     `SELECT body FROM requests WHERE id = :id`,
		"extension":           `SELECT load_extension('x')`,
		"a NUL byte":          "SELECT body FROM requests\x00",
		"an open string":      `SELECT 'x FROM requests`,
		"an open quoted name": `SELECT body FROM "requests`,
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := w.Rows(ctx, query)
			if err == nil {
				rows.Close()
				t.Fatal("the statement ran")
			}
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("error %v is not ErrRefused", err)
			}
			if err := w.Row(ctx, query).Scan(new(any)); err == nil {
				t.Fatal("Row ran the statement")
			}
		})
	}
}

func count(t *testing.T, db *sql.DB, where string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM requests WHERE ` + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTeamWritesStayInTheTeam(t *testing.T) {
	p, db := tenantSetup(t)
	ctx := context.Background()
	w := handle(t, p, ownerA)

	id, err := w.Insert(ctx, "requests", Set{"author_email": "owner@example.org", "body": "new"})
	if err != nil {
		t.Fatal(err)
	}
	var ws string
	if err := db.QueryRow(`SELECT workspace FROM requests WHERE id = ?`, id).Scan(&ws); err != nil || ws != "ws-a" {
		t.Fatalf("stored team %q (%v), want ws-a", ws, err)
	}
	// The caller cannot supply the team.
	for _, col := range []string{"workspace"} {
		if _, err := w.Insert(ctx, "requests", Set{"author_email": "x", "body": "y", col: "ws-b"}); !errors.Is(err, ErrRefused) {
			t.Fatalf("Insert naming %s: %v", col, err)
		}
		if _, err := w.Update(ctx, "requests", Set{col: "ws-b"}, "id = ?", id); !errors.Is(err, ErrRefused) {
			t.Fatalf("Update naming %s: %v", col, err)
		}
	}
	if _, err := w.Insert(ctx, "nowhere", Set{"a": 1}); !errors.Is(err, ErrUndeclared) {
		t.Fatalf("an undeclared table: %v", err)
	}
	if _, err := w.Insert(ctx, "requests", Set{`body" = 'x', "team`: "y"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("a column name carrying SQL: %v", err)
	}

	// Another team's row, by id and by predicate, is not changed.
	for name, f := range map[string]func() (int64, error){
		"update by id":   func() (int64, error) { return w.Update(ctx, "requests", Set{"body": "x"}, "id = ?", 3) },
		"update or true": func() (int64, error) { return w.Update(ctx, "requests", Set{"body": "x"}, "id = ? OR 1 = 1", 3) },
		"update subquery": func() (int64, error) {
			return w.Update(ctx, "requests", Set{"body": "x"}, "id IN (SELECT id FROM requests)")
		},
		"delete by id":      func() (int64, error) { return w.Delete(ctx, "requests", "id = ?", 3) },
		"baseline update":   func() (int64, error) { return w.Update(ctx, "resources", Set{"body": "x"}, "workspace IS NULL") },
		"baseline delete":   func() (int64, error) { return w.Delete(ctx, "resources", "") },
		"update other rows": func() (int64, error) { return w.Update(ctx, "resources", Set{"body": "x"}, "id = 3") },
	} {
		before := snapshot(t, db)
		n, err := f()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		after := snapshot(t, db)
		for k, v := range before {
			if strings.HasPrefix(k, "ws-b|") || strings.HasPrefix(k, "NULL|") {
				if after[k] != v {
					t.Fatalf("%s changed %s", name, k)
				}
			}
		}
		if name == "delete by id" && n != 0 {
			t.Fatalf("%s removed %d rows", name, n)
		}
	}
	// A where that tries to close the parenthesis and add an OR is refused.
	for _, where := range []string{"1) OR (1", "id = 1) OR (workspace = 'ws-b'", "(id = 1", "id = 1 -- x", "id = 1; DELETE FROM requests"} {
		if _, err := w.Update(ctx, "requests", Set{"body": "x"}, where); !errors.Is(err, ErrRefused) {
			t.Fatalf("where %q: %v", where, err)
		}
		if _, err := w.Delete(ctx, "requests", where); !errors.Is(err, ErrRefused) {
			t.Fatalf("delete where %q: %v", where, err)
		}
	}
	if count(t, db, `workspace = 'ws-b'`) != 1 {
		t.Fatal("team b lost a row")
	}
	// Its own row changes, and deleting everything touches only its own.
	if n, err := w.Update(ctx, "requests", Set{"body": "edited"}, "id = ?", 1); err != nil || n != 1 {
		t.Fatalf("own update: %d, %v", n, err)
	}
	if _, err := w.Delete(ctx, "requests", ""); err != nil {
		t.Fatal(err)
	}
	if count(t, db, `workspace = 'ws-a'`) != 0 || count(t, db, `workspace = 'ws-b'`) != 1 {
		t.Fatal("an empty where did not stay in the team")
	}
}

func snapshot(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, q := range []string{`SELECT COALESCE(workspace,'NULL') || '|r' || id, body FROM requests`, `SELECT COALESCE(workspace,'NULL') || '|x' || id, body FROM resources`} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}
			out[k] = v
		}
		rows.Close()
	}
	return out
}

func TestTeamCannotBeSuppliedByTheCaller(t *testing.T) {
	p, _ := tenantSetup(t)
	for name, ctx := range map[string]context.Context{
		"a bare context":                         context.Background(),
		"a forged identity":                      gateway.WithIdentity(context.Background(), ownerB),
		"a verified absence":                     verified.Mark(context.Background(), ""),
		"an identity without a team":             vctx(noTenant),
		"a verified tenant that is no tenant id": verified.Mark(context.Background(), "UPPER CASE"),
	} {
		if _, err := p.Team(ctx); !errors.Is(err, ErrNoTeam) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// An identity swapped in after verification changes nothing.
	ctx := gateway.WithIdentity(vctx(ownerA), ownerB)
	w, err := p.Team(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := bodies(t, w, `SELECT body FROM requests WHERE id = 3`); got != nil {
		t.Fatalf("a swapped identity reached %v", got)
	}
	// The zero handle names nothing.
	var zero Team
	if _, err := zero.Rows(context.Background(), `SELECT 1`); !errors.Is(err, ErrNoTeam) {
		t.Fatal(err)
	}
	if _, err := zero.Delete(context.Background(), "requests", ""); !errors.Is(err, ErrNoTeam) {
		t.Fatal(err)
	}
	if err := zero.Row(context.Background(), `SELECT 1`).Scan(new(int)); err == nil {
		t.Fatal("the zero handle ran a query")
	}
	// An app without tenancy has no team to give.
	regMu.Lock()
	saved := registry
	registry = nil
	regMu.Unlock()
	defer func() { regMu.Lock(); registry = saved; regMu.Unlock() }()
	plain, _ := setup(t)
	if _, err := plain.Team(vctx(ownerA)); !errors.Is(err, ErrNotTenanted) {
		t.Fatalf("untenanted: %v", err)
	}
}

func TestTeamInTxRollsBack(t *testing.T) {
	p, db := tenantSetup(t)
	w := handle(t, p, ownerA)
	boom := errors.New("boom")
	err := w.InTx(context.Background(), func(tx *Team) error {
		if _, err := tx.Insert(context.Background(), "requests", Set{"author_email": "x", "body": "gone"}); err != nil {
			return err
		}
		if got := bodies(t, tx, `SELECT body FROM requests WHERE body = 'gone'`); len(got) != 1 {
			t.Fatalf("the transaction cannot see its own row: %v", got)
		}
		return boom
	})
	if !errors.Is(err, boom) || count(t, db, `body = 'gone'`) != 0 {
		t.Fatalf("not rolled back: %v", err)
	}
	if err := w.InTx(context.Background(), func(tx *Team) error {
		return tx.InTx(context.Background(), func(*Team) error { return nil })
	}); err == nil {
		t.Fatal("a nested InTx was accepted")
	}
}

// A job reaches the team it was queued for, and a job with none reaches
// nothing.
func TestTeamInABackgroundJob(t *testing.T) {
	p, db := tenantSetup(t)
	q, err := jobs.New(context.Background(), db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		bodies []string
		err    error
	}
	got := make(chan result, 4)
	q.Handle("list", func(ctx context.Context, j jobs.Job) error {
		w, err := p.Team(ctx)
		if err != nil {
			got <- result{nil, err}
			return nil
		}
		rows, err := w.Rows(ctx, `SELECT body FROM requests`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var r result
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			r.bodies = append(r.bodies, s)
		}
		sort.Strings(r.bodies)
		got <- r
		return nil
	})
	rctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(rctx)
	if _, _, err := q.Enqueue(as(adminB), "list", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Enqueue(context.Background(), "list", nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case r := <-got:
			switch {
			case r.err != nil:
				if !errors.Is(r.err, ErrNoTeam) {
					t.Fatalf("a job with no tenant: %v", r.err)
				}
			case !same(r.bodies, "r3"):
				t.Fatalf("a job for ws-b read %v", r.bodies)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a job did not run")
		}
	}
}

const boatManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
tenancy:
  label: Team
  global:
    - table: currencies
      reason: The list of currencies belongs to no team
records:
  - table: boats
    label: Boats
    owner: owner_email
    tenant: team
    read: private
    change: private
  - table: bookings
    label: Bookings
    child_of: boats
    parent: boat_id
    tenant: team
`

const boatSchema = `
CREATE TABLE boats (id INTEGER PRIMARY KEY, owner_email TEXT NOT NULL, team TEXT, name TEXT NOT NULL);
CREATE TABLE bookings (id INTEGER PRIMARY KEY, boat_id INTEGER NOT NULL REFERENCES boats(id) ON DELETE CASCADE, team TEXT, note TEXT);
CREATE TABLE currencies (code TEXT PRIMARY KEY);
INSERT INTO currencies VALUES ('AUD');
INSERT INTO boats VALUES (1, 'a@example.org', 'ws-a', 'a-boat'), (2, 'b@example.org', 'ws-b', 'b-boat');
`

func boatSetup(t *testing.T, schema string) (*Policy, *sql.DB, error) {
	t.Helper()
	// Other tests register Unrestricted tables of their own manifests.
	regMu.Lock()
	saved := registry
	registry = nil
	regMu.Unlock()
	t.Cleanup(func() { regMu.Lock(); registry = saved; regMu.Unlock() })
	tenancyEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(boatManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	return p, db, err
}

func TestTeamChildTables(t *testing.T) {
	p, _, err := boatSetup(t, boatSchema)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w := handle(t, p, ownerA)
	if _, err := w.Insert(ctx, "bookings", Set{"boat_id": 2, "note": "into b"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a booking under another team's boat: %v", err)
	}
	if _, err := w.Insert(ctx, "bookings", Set{"note": "orphan"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("a booking naming no boat: %v", err)
	}
	id, err := w.Insert(ctx, "bookings", Set{"boat_id": 1, "note": "ok"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Update(ctx, "bookings", Set{"boat_id": 2}, "id = ?", id); !errors.Is(err, ErrRefused) {
		t.Fatalf("moving a booking to another boat: %v", err)
	}
	if got := bodies(t, w, `SELECT b.name || '/' || k.note FROM boats b JOIN bookings k ON k.boat_id = b.id`); !same(got, "a-boat/ok") {
		t.Fatalf("join read %v", got)
	}
}

func TestGlobalTablesAreTheReviewedEscapeHatch(t *testing.T) {
	p, _, err := boatSetup(t, boatSchema)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := p.Global("boats"); !errors.Is(err, ErrNoGlobal) {
		t.Fatalf("a tenanted table as global: %v", err)
	}
	if _, err := p.Global("nowhere"); !errors.Is(err, ErrNoGlobal) {
		t.Fatalf("an unlisted table: %v", err)
	}
	g, err := p.Global("currencies")
	if err != nil {
		t.Fatal(err)
	}
	var code string
	if err := g.Row(ctx, `SELECT code FROM currencies`).Scan(&code); err != nil || code != "AUD" {
		t.Fatalf("%q, %v", code, err)
	}
	if _, err := g.Exec(ctx, `INSERT INTO currencies VALUES ('NZD')`); err != nil {
		t.Fatal(err)
	}
	for name, query := range map[string]string{
		"names a tenanted table":  `SELECT name FROM boats`,
		"joins a tenanted table":  `SELECT c.code FROM currencies c JOIN "BOATS" ON 1`,
		"does not name the table": `SELECT 1`,
		"main schema":             `SELECT * FROM main.currencies`,
		"a comment":               `SELECT code FROM currencies --`,
		"names bookings in a sub": `SELECT code FROM currencies WHERE 1 IN (SELECT id FROM [bookings])`,
		"the catalogue":           `SELECT code FROM currencies, sqlite_schema`,
	} {
		if _, err := g.Rows(ctx, query); !errors.Is(err, ErrRefused) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := g.Exec(ctx, query); !errors.Is(err, ErrRefused) {
			t.Fatalf("exec %s: %v", name, err)
		}
	}
}

func TestStartRefusesWhatTheHandleCannotCover(t *testing.T) {
	for name, extra := range map[string]string{
		"an undeclared table with a team column":  `CREATE TABLE forgotten (id INTEGER PRIMARY KEY, team TEXT, body TEXT)`,
		"an undeclared table":                     `CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)`,
		"a view over a tenanted table":            `CREATE VIEW all_boats AS SELECT * FROM boats`,
		"a view over a tenanted table, commented": "CREATE VIEW v AS SELECT 1 /* x */ FROM Boats",
		"a virtual table":                         `CREATE VIRTUAL TABLE search USING fts5(body)`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := boatSetup(t, boatSchema+extra)
			if err == nil {
				t.Fatal("the app started")
			}
		})
	}
	// The kit's own tables and a view that reads only a global table are fine.
	if _, _, err := boatSetup(t, boatSchema+`CREATE TABLE kit_jobs_extra (id INTEGER); CREATE VIEW codes AS SELECT code FROM currencies`); err != nil {
		t.Fatal(err)
	}
}
