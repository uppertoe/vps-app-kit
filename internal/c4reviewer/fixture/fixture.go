// target: internal/c4reviewer/fixture/fixture.go (package fixture; not a
// test file, so the three C4 reviewer test packages can share it)
//
// Reviewer fixture for C4 (tenant lifecycle), written from the design note
// alone. It builds a tenancy app whose declared tables cover every shape the
// lifecycle calls must handle: a parent, its child and grandchild, a
// baseline table with children in each tenant, a table with a read flag, an
// on_behalf table and a table with no owner. It also keeps one undeclared
// table that happens to have a tenant-looking column.
//
// Every row's body is a unique marker, so a test can say exactly which rows
// went. Tenant values include neighbours that a prefix match, a LIKE or a
// GLOB would confuse with the tenant being expired, and look-alike values
// that only a byte-exact comparison keeps apart.
//
// Only the adapters in adapters.go name the C4 calls whose signatures the
// design leaves open. Change them there and leave the tests alone.
package fixture

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// Target is the tenant most tests expire.
const Target = "ws-a"

// Valid lists every valid tenant the fixture seeds. Each one is a prefix,
// a suffix, a LIKE pattern or a LIKE match of another:
//
//	ws      prefix of ws-a, ws-ab, ws_a, wsxa
//	ws-a    prefix of ws-ab; LIKE 'ws_a' matches it
//	ws-ab   starts with ws-a
//	ws_a    as a LIKE pattern matches ws-a and wsxa
//	wsxa    matched by LIKE 'ws_a'
//	xws-a   ends with ws-a
//	ws-b    an ordinary second tenant
var Valid = []string{"ws", "ws-a", "ws-ab", "ws_a", "wsxa", "xws-a", "ws-b"}

// LookAlikes are tenant values stored directly in the database that are
// not valid identifiers but resemble ws-a. No call may ever count or delete
// them, because no valid tenant equals them byte for byte.
var LookAlikes = []string{
	"WS-A", "Ws-a", "ws-a ", " ws-a", "ws-a\x00", "ws-a\n", "",
	"ws‐a", // U+2010 HYPHEN
	"wѕ-a", // Cyrillic dze for s
	"ws-а", // Cyrillic a
	"ｗｓ-a", // full-width ws
}

// Invalid are tenant arguments every lifecycle call must refuse with
// ownership.ErrNoTenant, without counting or deleting anything.
var Invalid = []string{
	"", "100", "0100", "1ws", "-ws", "_ws",
	"WS-A", "Ws-a", "ws-A",
	"ws-a\x00", "ws-a\x00x", "\x00",
	" ws-a", "ws-a ", "ws-a\n", "ws-a\t", "ws a",
	"ws.a", "ws/a", "ws:a", "ws'a", `ws"a`,
	"%", "_", "ws-%", "ws_%", "%ws-a%", "*", "ws-*", "ws-[a]", "?",
	"ws-a' OR '1'='1", "ws-a; DELETE FROM requests",
	"inf", "nan", "infinity",
	strings.Repeat("a", 65),
	"ws‐a", "wѕ-a", "ws-а", "ｗｓ-a",
}

// Long64 is the longest valid tenant.
var Long64 = "a" + strings.Repeat("b", 63)

// AppYAML declares tenancy and every table shape the lifecycle covers.
const AppYAML = `name: lifedemo
title: Lifecycle demo
subdomain: lifedemo
data_class: personal
tenancy:
  label: Workspace
  global:
    - {table: notes, reason: The reviewer's tests need a table the policy does not scope}
roles:
  - name: admin
    label: Administrator
records:
  - table: requests
    label: Requests
    owner: author_email
    tenant: ws
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
    tenant: ws
  - table: replies
    label: Replies
    child_of: comments
    parent: comment_id
    tenant: ws
  - table: resources
    label: Resources
    tenant: ws
    baseline: true
    read: public
    change: role:admin
    reason: Everyone in a workspace sees the resources they may book
  - table: bookings
    label: Bookings
    owner: booker_email
    child_of: resources
    parent: resource_id
    tenant: ws
    read: private
    change: private
  - table: recipes
    label: Recipes
    owner: author_email
    tenant: ws
    read: private
    change: private
    read_flag: shared
    reason: An author may share a recipe with everyone in the workspace
  - table: loans
    label: Loans
    owner: borrower_email
    tenant: ws
    read: managed:admin
    change: role:admin
    create: on_behalf:admin
    recorded_by: lent_by
  - table: notices
    label: Notices
    tenant: ws
    read: public
    change: role:admin
    create: public
    reason: Every member reads the notices, and anyone may post one
`

// Declared lists the tenanted tables AppYAML declares.
var Declared = []string{"requests", "comments", "replies", "resources", "bookings", "recipes", "loans", "notices"}

// Schema builds every table. Children reference their parents with
// ON DELETE CASCADE, as the kit's start-up message recommends. notes is
// not declared in app.yaml.
func Schema(onDelete string) string {
	return fmt.Sprintf(`
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, ws TEXT, body TEXT NOT NULL UNIQUE);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) %[1]s, ws TEXT, body TEXT NOT NULL UNIQUE);
CREATE TABLE replies (id INTEGER PRIMARY KEY, comment_id INTEGER NOT NULL REFERENCES comments(id) %[1]s, ws TEXT, body TEXT NOT NULL UNIQUE);
CREATE TABLE resources (id INTEGER PRIMARY KEY, ws TEXT, body TEXT NOT NULL UNIQUE);
CREATE TABLE bookings (id INTEGER PRIMARY KEY, resource_id INTEGER NOT NULL REFERENCES resources(id) %[1]s, booker_email TEXT NOT NULL, ws TEXT, body TEXT NOT NULL UNIQUE);
CREATE TABLE recipes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, ws TEXT, shared INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL UNIQUE);
CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, lent_by TEXT NOT NULL, ws TEXT, body TEXT NOT NULL UNIQUE);
CREATE TABLE notices (id INTEGER PRIMARY KEY, ws TEXT, body TEXT NOT NULL UNIQUE);
CREATE TABLE notes (id INTEGER PRIMARY KEY, ws TEXT, body TEXT NOT NULL UNIQUE);
`, onDelete)
}

// Cascade and NoAction are the two foreign-key actions the fixture builds.
const (
	Cascade  = "ON DELETE CASCADE"
	NoAction = ""
)

// Env sets what a tenancy app needs to start.
func Env(t testing.TB) {
	t.Helper()
	t.Setenv(ownership.SettingTenant, "true")
	t.Setenv(gateway.EnvAssertion, "enforce")
}

// OpenDB opens a fresh database and runs each statement block.
func OpenDB(t testing.TB, sqlText ...string) *sql.DB {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, s := range sqlText {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	return db
}

// Manifest parses AppYAML.
func Manifest(t testing.TB) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(AppYAML))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Tenanted() {
		t.Fatal("the fixture declares tenancy but Tenanted says it does not")
	}
	return m
}

// Setup builds the seeded database with cascading foreign keys and its
// policy.
func Setup(t testing.TB) (*ownership.Policy, *sql.DB) {
	return SetupWith(t, Cascade)
}

// SetupWith builds the seeded database with the given foreign-key action.
func SetupWith(t testing.TB, onDelete string) (*ownership.Policy, *sql.DB) {
	t.Helper()
	Env(t)
	db := OpenDB(t, Schema(onDelete))
	Seed(t, db)
	p, err := ownership.New(context.Background(), db, Manifest(t))
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

// Seed adds the baseline, then one family of rows for every valid tenant,
// every look-alike and NULL. Every child is in its parent's tenant, except
// bookings on the baseline resource, which belong to the booking's tenant
// as CreateUnder stores them.
func Seed(t testing.TB, db *sql.DB) {
	t.Helper()
	exec(t, db, `INSERT INTO resources(id, ws, body) VALUES (1, NULL, 'res-baseline')`)
	values := []any{nil}
	for _, v := range Valid {
		values = append(values, v)
	}
	for _, v := range LookAlikes {
		values = append(values, v)
	}
	for i, v := range values {
		m := fmt.Sprintf("%d", i) // marker suffix; the tenant may not be printable
		req := insert(t, db, `INSERT INTO requests(author_email, ws, body) VALUES ('owner@example.org', ?, ?)`, v, "req-"+m)
		com := insert(t, db, `INSERT INTO comments(request_id, ws, body) VALUES (?, ?, ?)`, req, v, "com-"+m)
		insert(t, db, `INSERT INTO replies(comment_id, ws, body) VALUES (?, ?, ?)`, com, v, "rep-"+m)
		res := insert(t, db, `INSERT INTO resources(ws, body) VALUES (?, ?)`, v, "res-"+m)
		insert(t, db, `INSERT INTO bookings(resource_id, booker_email, ws, body) VALUES (?, 'owner@example.org', ?, ?)`, res, v, "book-own-"+m)
		insert(t, db, `INSERT INTO bookings(resource_id, booker_email, ws, body) VALUES (1, 'owner@example.org', ?, ?)`, v, "book-base-"+m)
		insert(t, db, `INSERT INTO recipes(author_email, ws, shared, body) VALUES ('owner@example.org', ?, 1, ?)`, v, "rec-shared-"+m)
		insert(t, db, `INSERT INTO recipes(author_email, ws, shared, body) VALUES ('peer@example.org', ?, 0, ?)`, v, "rec-private-"+m)
		insert(t, db, `INSERT INTO loans(borrower_email, lent_by, ws, body) VALUES ('owner@example.org', 'admin@example.org', ?, ?)`, v, "loan-"+m)
		insert(t, db, `INSERT INTO notices(ws, body) VALUES (?, ?)`, v, "not-"+m)
		insert(t, db, `INSERT INTO notes(ws, body) VALUES (?, ?)`, v, "note-"+m)
	}
}

func exec(t testing.TB, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%v: %s", err, q)
	}
}

func insert(t testing.TB, db *sql.DB, q string, args ...any) int64 {
	t.Helper()
	res, err := db.Exec(q, args...)
	if err != nil {
		t.Fatalf("%v: %s", err, q)
	}
	id, _ := res.LastInsertId()
	return id
}

// Exec runs a statement or fails the test.
func Exec(t testing.TB, db *sql.DB, q string, args ...any) { t.Helper(); exec(t, db, q, args...) }

// Insert runs an INSERT and returns the new row's id.
func Insert(t testing.TB, db *sql.DB, q string, args ...any) int64 {
	t.Helper()
	return insert(t, db, q, args...)
}

// Row is one row of a table as the fixture tracks it.
type Row struct {
	Table, Body string
	Tenant      sql.NullString
}

func (r Row) String() string {
	ws := "NULL"
	if r.Tenant.Valid {
		ws = fmt.Sprintf("%q", r.Tenant.String)
	}
	return fmt.Sprintf("%s/%s(ws=%s)", r.Table, r.Body, ws)
}

// AllTables lists the declared tables and the undeclared notes table.
func AllTables() []string { return append(append([]string(nil), Declared...), "notes") }

// Rows returns every row of every fixture table, keyed by table and body.
func Rows(t testing.TB, db *sql.DB) map[string]Row {
	t.Helper()
	out := map[string]Row{}
	for _, tbl := range AllTables() {
		rows, err := db.Query(`SELECT body, ws FROM "` + tbl + `"`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var r Row
			r.Table = tbl
			if err := rows.Scan(&r.Body, &r.Tenant); err != nil {
				t.Fatal(err)
			}
			out[tbl+"/"+r.Body] = r
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out
}

// Of reports whether the row's tenant is exactly tenant, byte for byte.
func (r Row) Of(tenant string) bool { return r.Tenant.Valid && r.Tenant.String == tenant }

// Declares reports whether the row's table is declared in app.yaml.
func (r Row) Declares() bool { return r.Table != "notes" }

// Expected counts, per declared table, the rows Expire(tenant) must delete,
// from a snapshot taken before.
func Expected(before map[string]Row, tenant string) (map[string]int64, int64) {
	per := map[string]int64{}
	var total int64
	for _, r := range before {
		if r.Declares() && r.Of(tenant) {
			per[r.Table]++
			total++
		}
	}
	return per, total
}

// CheckOnlyTenantGone fails the test unless after is exactly before less
// the declared rows whose tenant is exactly tenant.
func CheckOnlyTenantGone(t testing.TB, before, after map[string]Row, tenant string) {
	t.Helper()
	var wrongGone, wrongKept, appeared []string
	for k, r := range before {
		_, kept := after[k]
		shouldGo := r.Declares() && r.Of(tenant)
		switch {
		case shouldGo && kept:
			wrongKept = append(wrongKept, r.String())
		case !shouldGo && !kept:
			wrongGone = append(wrongGone, r.String())
		}
	}
	for k, r := range after {
		if _, ok := before[k]; !ok {
			appeared = append(appeared, r.String())
		}
	}
	sort.Strings(wrongGone)
	sort.Strings(wrongKept)
	sort.Strings(appeared)
	if len(wrongGone) > 0 {
		t.Errorf("Expire(%q) deleted rows that are not the tenant's: %v", tenant, wrongGone)
	}
	if len(wrongKept) > 0 {
		t.Errorf("Expire(%q) left the tenant's rows behind: %v", tenant, wrongKept)
	}
	if len(appeared) > 0 {
		t.Errorf("rows appeared during Expire(%q): %v", tenant, appeared)
	}
}

// CheckUnchanged fails the test unless after equals before.
func CheckUnchanged(t testing.TB, before, after map[string]Row, what string) {
	t.Helper()
	if len(before) != len(after) {
		t.Errorf("%s changed the row count: %d before, %d after", what, len(before), len(after))
	}
	for k, r := range before {
		if a, ok := after[k]; !ok {
			t.Errorf("%s deleted %s", what, r)
		} else if a != r {
			t.Errorf("%s changed %s to %s", what, r, a)
		}
	}
	for k, r := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("%s added %s", what, r)
		}
	}
}

// Dump returns every row of every table in the database, kit tables and
// sqlite_master included, as strings, so a test can show that a call added
// or changed nothing anywhere.
func Dump(t testing.TB, db *sql.DB) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	names := []string{}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	rows.Close()
	names = append(names, "sqlite_master")
	for _, n := range names {
		rs, err := db.Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rs.Columns()
		for rs.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rs.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out[fmt.Sprintf("%s:%q", n, vals)] = true
		}
		rs.Close()
	}
	return out
}

// Sum adds a per-table map.
func Sum(m map[string]int64) int64 {
	var n int64
	for _, v := range m {
		n += v
	}
	return n
}

// SameCounts compares two per-table maps, treating a missing table as 0.
func SameCounts(a, b map[string]int64) bool {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	for k := range keys {
		if a[k] != b[k] {
			return false
		}
	}
	return true
}
