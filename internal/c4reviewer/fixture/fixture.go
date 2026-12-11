// Package fixture builds a real file for each team, using the same record
// keys across neighboring team names. Unique markers let lifecycle tests
// verify exactly which records survived expiry.
package fixture

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/teamfiles"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// Target is the team most tests expire.
const Target = "ws-a"

// Valid lists every valid team the fixture seeds. Each one is a prefix,
// a suffix, a LIKE pattern or a LIKE match of another:
//
//	ws      prefix of ws-a, ws-ab, ws_a, wsxa
//	ws-a    prefix of ws-ab; LIKE 'ws_a' matches it
//	ws-ab   starts with ws-a
//	ws_a    as a LIKE pattern matches ws-a and wsxa
//	wsxa    matched by LIKE 'ws_a'
//	xws-a   ends with ws-a
//	ws-b    an ordinary second team
var Valid = []string{"ws", "ws-a", "ws-ab", "ws_a", "wsxa", "xws-a", "ws-b"}

// Invalid are team arguments every lifecycle call must refuse with
// ownership.ErrNoTeam, without counting or deleting anything.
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

// Long64 is the longest valid team.
var Long64 = "a" + strings.Repeat("b", 63)

// AppYAML declares teams and every table shape the lifecycle covers.
const AppYAML = `name: lifedemo
title: Lifecycle demo
subdomain: lifedemo
data_class: personal
teams:
  label: Team
roles:
  - name: admin
    label: Administrator
records:
  - table: requests
    label: Requests
    owner: author_email
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
  - table: replies
    label: Replies
    child_of: comments
    parent: comment_id
  - table: resources
    label: Resources
    read: public
    change: role:admin
    reason: Everyone in a team sees the resources they may book
  - table: bookings
    label: Bookings
    owner: booker_email
    child_of: resources
    parent: resource_id
    read: private
    change: private
  - table: recipes
    label: Recipes
    owner: author_email
    read: private
    change: private
    read_flag: shared
    reason: An author may share a recipe with everyone in the team
  - table: loans
    label: Loans
    owner: borrower_email
    read: managed:admin
    change: role:admin
    create: on_behalf:admin
    recorded_by: lent_by
  - table: notices
    label: Notices
    read: public
    change: role:admin
    create: public
    reason: Every member reads the notices, and anyone may post one
`

// Declared lists the team-scoped tables AppYAML declares.
var Declared = []string{"requests", "comments", "replies", "resources", "bookings", "recipes", "loans", "notices"}

const teamSchema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL UNIQUE);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, body TEXT NOT NULL UNIQUE);
CREATE TABLE replies (id INTEGER PRIMARY KEY, comment_id INTEGER NOT NULL REFERENCES comments(id) ON DELETE CASCADE, body TEXT NOT NULL UNIQUE);
CREATE TABLE resources (id INTEGER PRIMARY KEY, body TEXT NOT NULL UNIQUE);
CREATE TABLE bookings (id INTEGER PRIMARY KEY, resource_id INTEGER NOT NULL REFERENCES resources(id) ON DELETE CASCADE, booker_email TEXT NOT NULL, body TEXT NOT NULL UNIQUE);
CREATE TABLE recipes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, shared INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL UNIQUE);
CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, lent_by TEXT NOT NULL, body TEXT NOT NULL UNIQUE);
CREATE TABLE notices (id INTEGER PRIMARY KEY, body TEXT NOT NULL UNIQUE);

`

// Env sets what a teams app needs to start.
func Env(t testing.TB) {
	t.Helper()
	t.Setenv(ownership.SettingTeam, "true")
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
	if !m.TeamScoped() {
		t.Fatal("the fixture declares teams but TeamScoped says it does not")
	}
	return m
}

// Dataset holds the application database and its team store.
type Dataset struct {
	App   *sql.DB
	Files *teamstore.Store
}

func Setup(t testing.TB) (*ownership.Policy, *Dataset) {
	t.Helper()
	Env(t)
	app := OpenDB(t)
	store, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: fstest.MapFS{"0001_records.sql": {Data: []byte(teamSchema)}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close(); teamfiles.Clear() })
	p, err := ownership.NewWithStore(context.Background(), app, store, Manifest(t))
	if err != nil {
		t.Fatal(err)
	}
	data := &Dataset{App: app, Files: store}
	for _, team := range Valid {
		data.Seed(t, team)
	}
	return p, data
}

// Seed creates one family of application records in the named team's file.
func (d *Dataset) Seed(t testing.TB, team string) {
	t.Helper()
	ctx := verified.Mark(context.Background(), team)
	if err := d.Files.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	err := d.Files.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO requests VALUES (1,'owner@example.org','request');
INSERT INTO comments VALUES (1,1,'comment');
INSERT INTO replies VALUES (1,1,'reply');
INSERT INTO resources VALUES (1,'resource');
INSERT INTO bookings VALUES (1,1,'owner@example.org','booking');
INSERT INTO recipes VALUES (1,'owner@example.org',0,'recipe');
INSERT INTO loans VALUES (1,'owner@example.org','admin@example.org','loan');
INSERT INTO notices VALUES (1,'notice');`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Row is one row of a table as the fixture tracks it.
type Row struct {
	Table, Body string
	Team        string
}

func (r Row) String() string {
	return fmt.Sprintf("%s/%s (%s)", r.Table, r.Body, r.Team)
}

// Rows snapshots each existing team file and its application rows.
func Rows(t testing.TB, d *Dataset) map[string]Row {
	t.Helper()
	out := map[string]Row{}
	teams, err := d.Files.Teams()
	if err != nil {
		t.Fatal(err)
	}
	for _, team := range teams {
		ctx := verified.Mark(context.Background(), team)
		err := d.Files.Read(ctx, func(rd teamstore.Reader) error {
			for _, table := range Declared {
				rows, err := rd.QueryContext(ctx, `SELECT body FROM "`+table+`"`)
				if err != nil {
					return err
				}
				for rows.Next() {
					var body string
					if err := rows.Scan(&body); err != nil {
						rows.Close()
						return err
					}
					out[team+"/"+table+"/"+body] = Row{Table: table, Body: body, Team: team}
				}
				if err := rows.Close(); err != nil {
					return err
				}
				if err := rows.Err(); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (r Row) Of(team string) bool { return r.Team == team }

// Expected counts, per declared table, the rows Expire(team) must delete,
// from a snapshot taken before.
func Expected(before map[string]Row, team string) (map[string]int64, int64) {
	per := map[string]int64{}
	var total int64
	for _, r := range before {
		if r.Of(team) {
			per[r.Table]++
			total++
		}
	}
	return per, total
}

// CheckOnlyTeamGone fails the test unless after is exactly before less
// the declared rows whose team is exactly team.
func CheckOnlyTeamGone(t testing.TB, before, after map[string]Row, team string) {
	t.Helper()
	var wrongGone, wrongKept, appeared []string
	for k, r := range before {
		_, kept := after[k]
		shouldGo := r.Of(team)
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
		t.Errorf("Expire(%q) deleted rows that are not the team's: %v", team, wrongGone)
	}
	if len(wrongKept) > 0 {
		t.Errorf("Expire(%q) left the team's rows behind: %v", team, wrongKept)
	}
	if len(appeared) > 0 {
		t.Errorf("rows appeared during Expire(%q): %v", team, appeared)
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
