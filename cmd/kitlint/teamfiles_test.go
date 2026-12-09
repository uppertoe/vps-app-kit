package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const teamFilesManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
teams:
  label: Team
  storage: files
records:
  - table: requests
    label: Requests
    owner: author_email
    read: private
    change: private
`

func lintTeamFilesApp(t *testing.T, manif string, goFiles map[string]string) []finding {
	t.Helper()
	root := t.TempDir()
	for name, src := range goFiles {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := manifest.Parse([]byte(manif))
	if err != nil {
		t.Fatal(err)
	}
	got, err := checkTeamFiles(root, m)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestTeamFilesFindings(t *testing.T) {
	for name, c := range map[string]struct{ src, rule, want string }{
		"create table": {`package store
func f(db interface{ Exec(string, ...any) }) { db.Exec("CREATE TABLE extra (id TEXT)") }`, "teamfiles", "belongs in a migration"},
		"create index split across literals": {`package store
func f(db interface{ Exec(string, ...any) }) { db.Exec("create " + "unique index i on t(a)") }`, "teamfiles", "belongs in a migration"},
		"alter table": {"package store\nvar q = `ALTER TABLE requests ADD COLUMN x TEXT`", "teamfiles", "belongs in a migration"},
		"attach": {`package store
var q = "ATTACH DATABASE '/data/other.db' AS o"`, "teamfiles", "second database file"},
		"vacuum into": {`package store
var q = "VACUUM main INTO '/tmp/x.db'"`, "teamfiles", "second database file"},
		"load_extension": {`package store
var q = "SELECT load_extension('x')"`, "teamfiles", "second database file"},
		"sql.Open": {`package store
import "database/sql"
func f() { sql.Open("sqlite", "x.db") }`, "teamfiles", "opens a database file"},
		"OpenWith": {`package store
import "github.com/uppertoe/vps-app-kit/sqlitex"
func f() { sqlitex.OpenWith("x.db", nil) }`, "teamfiles", "opens a database file"},
		"a second sqlitex.Open": {`package store
import "github.com/uppertoe/vps-app-kit/sqlitex"
func f() { sqlitex.Open("a.db"); sqlitex.Open("b.db") }`, "teamfiles", "more than once"},
		"a GET literal that executes": {`package web
func routes(rt interface{ HandleFunc(string, any, any) }, db interface{ Exec(string, ...any) }) {
	rt.HandleFunc("GET /touch", nil, func() { db.Exec("x") })
}`, "get-writes", "it calls Exec"},
		"a GET literal that runs INSERT": {`package web
func routes(rt interface{ HandleFunc(string, any, any) }) {
	rt.HandleFunc("GET /touch", nil, func() { run("INSERT INTO log(a) VALUES (1)") })
}`, "get-writes", "INSERT SQL"},
		"a GET method that writes through the store": {`package web
type S struct{}
func (s *S) show() { s.store.Visit() }
func (s *S) routes(rt interface{ HandleFunc(string, any, any) }) { rt.HandleFunc("GET /show", nil, s.show) }
type St struct{}
func (st *St) Visit() { st.tx.Tx(nil, nil) }`, "get-writes", "through show through Visit it calls Tx"},
	} {
		t.Run(name, func(t *testing.T) {
			got := lintTeamFilesApp(t, teamFilesManifest, map[string]string{"internal/x/x.go": c.src})
			var seen []string
			for _, f := range got {
				if f.rule == c.rule && strings.Contains(f.msg, c.want) {
					return
				}
				seen = append(seen, f.rule+": "+f.msg)
			}
			t.Errorf("no %s finding with %q: %v", c.rule, c.want, seen)
		})
	}
}

func TestTeamFilesAcceptsAnOrdinaryApp(t *testing.T) {
	got := lintTeamFilesApp(t, teamFilesManifest, map[string]string{"internal/x/x.go": `package web
import "github.com/uppertoe/vps-app-kit/sqlitex"
type S struct{ st interface{ Read(any, any) error; Tx(any, any) error } }
func open() { sqlitex.Open("app.db") }
func (s *S) list() { s.st.Read(nil, nil) }
func (s *S) save() { s.st.Tx(nil, nil) }
func routes(rt interface{ HandleFunc(string, any, any) }, s *S) {
	rt.HandleFunc("GET /list", nil, s.list)
	rt.HandleFunc("POST /save", nil, s.save)
	rt.HandleFunc("GET /x", nil, func() { _ = "SELECT body FROM requests WHERE id = ?" })
}
`})
	if len(got) != 0 {
		t.Errorf("findings on an ordinary app: %v", got)
	}
}

func TestTeamFilesOnlyForFileStorage(t *testing.T) {
	rows := strings.Replace(strings.Replace(teamFilesManifest, "  storage: files\n", "", 1), "    owner: author_email\n", "    owner: author_email\n    team: team\n", 1)
	got := lintTeamFilesApp(t, rows, map[string]string{"x.go": "package x\nvar q = \"CREATE TABLE t (a)\"\nvar r = \"ATTACH x\"\n"})
	if len(got) != 0 {
		t.Errorf("an app that keeps teams in rows got %v", got)
	}
}
