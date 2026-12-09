package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const hdr = "package store\n"

// Each snippet is a way round the team handle, and each must be found.
func TestTeamRefusesEveryRouteAroundTheHandle(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"QueryContext on a handle": {hdr + `import ("context"; "database/sql")
func f(ctx context.Context, db *sql.DB) { db.QueryContext(ctx, "SELECT 1") }`, "QueryContext"},
		"the type itself": {hdr + `import "database/sql"
type S struct{ db *sql.DB }`, "sql.DB"},
		"an aliased import": {hdr + `import dbsql "database/sql"
type S struct{ tx *dbsql.Tx }`, "sql.Tx"},
		"a method value": {hdr + `func f(db any) { q := db.(interface{ Exec(string, ...any) }).Exec; _ = q }`, "Exec"},
		"an interface standing in for the handle": {hdr + `import ("context"; "database/sql")
type querier interface { QueryRowContext(context.Context, string, ...any) *sql.Row }`, "QueryRowContext"},
		"a prepared statement": {hdr + `func f(db interface{ Prepare(string) (any, error) }) { db.Prepare("SELECT 1") }`, "Prepare"},
		"a transaction": {hdr + `import ("context"; "database/sql")
func f(ctx context.Context, d *sql.DB) { d.BeginTx(ctx, nil) }`, "BeginTx"},
		"a connection": {hdr + `func f(d interface{ Conn() }) { d.Conn() }`, "Conn"},
		"opening a database": {hdr + `import "database/sql"
func f() { sql.Open("sqlite", "x.db") }`, "sql.Open"},
		"a dot import": {hdr + `import . "database/sql"
var _ = ErrNoRows`, "dot import"},
		"the sqlite driver": {hdr + `import _ "modernc.org/sqlite"`, "modernc.org/sqlite"},
		"sqlx": {hdr + `import "github.com/jmoiron/sqlx"
var _ = sqlx.Open`, "sqlx"},
		"an ORM": {hdr + `import "gorm.io/gorm"
var _ gorm.DB`, "gorm.io"},
		"reflection": {hdr + `import "reflect"
var _ = reflect.ValueOf`, "reflect"},
		"unsafe": {hdr + `import "unsafe"
var _ unsafe.Pointer`, "unsafe"},
		"a forged identity": {hdr + `import ("context"; "github.com/uppertoe/vps-app-kit/gateway")
func f(ctx context.Context, ws string) context.Context { return gateway.WithIdentity(ctx, gateway.Identity{Tenant: ws}) }`, "WithIdentity"},
		"a forged identity, aliased": {hdr + `import ("context"; gw "github.com/uppertoe/vps-app-kit/gateway")
func f(ctx context.Context, ws string) { _ = gw.WithIdentity; _ = ctx; _ = ws }`, "WithIdentity"},
		"a tenant from the caller": {hdr + `import own "github.com/uppertoe/vps-app-kit/ownership"
var all = own.Unrestricted("requests", "r")
func f(ws string) { _ = all.ScopeIn(ws) }`, "ScopeIn"},
		"a grant in a tenant from the caller": {hdr + `func f(e interface{ GrantIn(int, int, string) }, ws string) { e.GrantIn(1, 1, ws) }`, "GrantIn"},
		"a record created for a tenant":       {hdr + `func f(e interface{ CreateForTenant(string, string) }) { e.CreateForTenant("a", "b") }`, "CreateForTenant"},
		"a child created for a tenant":        {hdr + `func f(e interface{ CreateUnderForTenant(int, string, string) }) { e.CreateUnderForTenant(1, "a", "b") }`, "CreateUnderForTenant"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := lintTeamSource("internal/store/store.go", []byte(c.src))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) == 0 {
				t.Fatal("not found")
			}
			var all []string
			for _, f := range got {
				if f.rule != "team" {
					t.Fatalf("rule %q", f.rule)
				}
				all = append(all, f.msg)
			}
			if !strings.Contains(strings.Join(all, "\n"), c.want) {
				t.Fatalf("no finding mentions %q:\n%s", c.want, strings.Join(all, "\n"))
			}
		})
	}
}

// Code that uses the handle, and code that merely shares a name, is clean.
func TestTeamLeavesTheHandleAlone(t *testing.T) {
	for name, src := range map[string]string{
		"the handle": hdr + `import ("context"; own "github.com/uppertoe/vps-app-kit/ownership")
func f(ctx context.Context, p *own.Policy) error {
	w, err := p.Team(ctx)
	if err != nil { return err }
	rows, err := w.Rows(ctx, "SELECT body FROM requests")
	if err != nil { return err }
	defer rows.Close()
	_, err = w.Insert(ctx, "requests", own.Set{"body": "x"})
	_, err = w.Update(ctx, "requests", own.Set{"body": "y"}, "id = ?", 1)
	_, err = w.Delete(ctx, "requests", "id = ?", 1)
	return w.InTx(ctx, func(tx *own.Team) error { return nil })
}`,
		"a global table": hdr + `import ("context"; own "github.com/uppertoe/vps-app-kit/ownership")
func f(ctx context.Context, p *own.Policy) { g, _ := p.Global("currencies"); g.Rows(ctx, "SELECT code FROM currencies") }`,
		"errors and nulls": hdr + `import ("database/sql"; "errors")
func f(err error) sql.NullString { if errors.Is(err, sql.ErrNoRows) { return sql.NullString{} }; return sql.NullString{} }`,
		"a request's query string": hdr + `import "net/http"
func f(r *http.Request) string { return r.URL.Query().Get("q") }`,
		"a net connection type": hdr + `import "net"
var _ net.Conn`,
		"rows from the handle": hdr + `import "database/sql"
func scan(rows *sql.Rows) error { return rows.Scan() }`,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := lintTeamSource("internal/store/store.go", []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 0 {
				t.Fatalf("flagged: %v", got)
			}
		})
	}
}

const teamApp = `name: demo
title: Demo
subdomain: demo
data_class: personal
tenancy:
  label: Team
  global:
    - table: currencies
      reason: The list of currencies belongs to no team
records:
  - table: requests
    label: Requests
    owner: author_email
    tenant: team
    read: private
    change: private
`

func teamRepo(t *testing.T, manifestText string, files map[string]string) (string, *manifest.Manifest) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.yaml"), []byte(manifestText), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, b := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := manifest.Parse([]byte(manifestText))
	if err != nil {
		t.Fatal(err)
	}
	return root, m
}

func TestTeamMigrations(t *testing.T) {
	for name, c := range map[string]struct {
		sql  string
		want string
	}{
		"a forgotten table":                {"CREATE TABLE boats (id INTEGER PRIMARY KEY, team TEXT);", "boats"},
		"a forgotten table, quoted":        {"create table if not exists \"Boats\" (id integer);", "boats"},
		"a view over a tenanted table":     {"CREATE VIEW mine AS SELECT * FROM requests;", "view mine"},
		"a virtual table":                  {"CREATE VIRTUAL TABLE search USING fts5(body);", "search"},
		"declared and global are fine":     {"CREATE TABLE requests (id INTEGER); CREATE TABLE currencies (code TEXT); CREATE TABLE kit_x (a INT);", ""},
		"a view over a global table":       {"CREATE TABLE currencies (code TEXT); CREATE VIEW c AS SELECT code FROM currencies;", ""},
		"a commented-out table is ignored": {"-- CREATE TABLE boats (id INTEGER);\nCREATE TABLE requests (id INTEGER);", ""},
	} {
		t.Run(name, func(t *testing.T) {
			root, m := teamRepo(t, teamApp, map[string]string{"internal/store/migrations/0001.sql": c.sql})
			got, err := checkTeam(root, m)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case c.want == "" && len(got) != 0:
				t.Fatalf("flagged: %v", got)
			case c.want != "" && (len(got) != 1 || !strings.Contains(got[0].msg, c.want)):
				t.Fatalf("got %v, want one finding about %q", got, c.want)
			}
		})
	}
}

// An app without tenancy is not held to any of it, and the findings fail
// the run, unlike the ownership warnings.
func TestTeamAppliesOnlyToATenantedApp(t *testing.T) {
	plain := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n"
	root, m := teamRepo(t, plain, map[string]string{"internal/store/s.go": hdr + "import \"database/sql\"\nvar _ *sql.DB\n"})
	if got, err := checkTeam(root, m); err != nil || len(got) != 0 {
		t.Fatalf("an app without tenancy: %v, %v", got, err)
	}
	root, m = teamRepo(t, teamApp, map[string]string{
		"internal/store/s.go":      hdr + "import \"database/sql\"\nvar _ *sql.DB\n",
		"internal/store/s_test.go": hdr + "import \"database/sql\"\nvar _ *sql.DB\n",
		"testdata/x.go":            hdr + "import \"database/sql\"\nvar _ *sql.DB\n",
	})
	got, err := checkTeam(root, m)
	if err != nil || len(got) != 1 || got[0].rule != "team" {
		t.Fatalf("a tenanted app: %v, %v (tests and testdata are not shipped)", got, err)
	}
}
