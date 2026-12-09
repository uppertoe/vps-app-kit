// target: internal/c1reviewer/teams (a new directory; package teams_test)
//
// These are external tests of ownership. They live in a package of their own
// so that their package-level Unrestricted values, and any process-wide
// teams state the implementation keeps, cannot leak into ownership's own
// tests or into the plain-app invariants in internal/c1reviewer/plain.
//
// Reviewer tests for C1 (teams), written from the design note alone. This
// file holds the shared fixture: a database seeded from testdata/teams,
// the policy built from testdata/teams/app.yaml, and the readers.
//
// Two calls are written through adapters below (createFor and
// createForTeam), because the design note says what they answer but not
// their exact signatures. If the implementation differs, change only the
// adapters.
package teams_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// Readers. The same address, owner@example.org, is a member of both
// teams, so only the team condition separates its two records.
var (
	ownerA   = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Team: "alpha"}
	peerA    = gateway.Identity{Email: "peer@example.org", Roles: []string{"user"}, Team: "alpha"}
	adminA   = gateway.Identity{Email: "admin@example.org", Roles: []string{"user", "admin"}, Team: "alpha"}
	ownerB   = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Team: "beta"}
	adminB   = gateway.Identity{Email: "boss@example.org", Roles: []string{"user", "admin"}, Team: "beta"}
	adminNil = gateway.Identity{Email: "admin@example.org", Roles: []string{"user", "admin"}}
	networkA = gateway.Identity{Roles: []string{"user"}, Team: "alpha"}
	cardNil  = gateway.Identity{Card: "Test card", Roles: []string{"user"}}
)

type reader struct {
	name string
	ctx  context.Context
}

func as(id gateway.Identity) context.Context {
	return verified.MarkPerson(verified.Mark(gateway.WithIdentity(context.Background(), id), id.Team), id.Email, id.Card, id.Roles)
}

// readers is every reader the cross-team tests try, the visitor with no
// identity included.
func readers() []reader {
	return []reader{
		{"owner in alpha", as(ownerA)},
		{"peer in alpha", as(peerA)},
		{"administrator in alpha", as(adminA)},
		{"owner@ in beta", as(ownerB)},
		{"administrator in beta", as(adminB)},
		{"administrator with no team", as(adminNil)},
		{"network in alpha", as(networkA)},
		{"card with no team", as(cardNil)},
		{"visitor", context.Background()},
	}
}

// teamsEnv sets the settings a teams app needs to start.
func teamsEnv(t *testing.T) {
	t.Helper()
	t.Setenv(ownership.SettingTeam, "true")
	t.Setenv(gateway.EnvAssertion, "enforce")
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "teams", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func openDB(t *testing.T, sqlText ...string) *sql.DB {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, s := range sqlText {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func teamsManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(readFixture(t, "app.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if !m.TeamScoped() {
		t.Fatal("the fixture declares teams but TeamScoped says it does not")
	}
	return m
}

// setup builds the seeded database and the policy.
func setup(t *testing.T) (*ownership.Policy, *sql.DB) {
	t.Helper()
	teamsEnv(t)
	db := openDB(t, readFixture(t, "schema.sql"), readFixture(t, "seed.sql"))
	p, err := ownership.New(context.Background(), db, teamsManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

// bodies lists the bodies of the rows a scope admits, sorted.
func bodies(t *testing.T, db *sql.DB, table string, sc ownership.Scope) []string {
	t.Helper()
	cond, args, err := sc.Where(table)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT body FROM "`+table+`" WHERE `+cond+` ORDER BY body`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func body(t *testing.T, db *sql.DB, table string, id int) (string, bool) {
	t.Helper()
	var b string
	err := db.QueryRow(`SELECT body FROM "`+table+`" WHERE id = ?`, id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return b, true
}

func teamOf(t *testing.T, db *sql.DB, table string, id int64) sql.NullString {
	t.Helper()
	var s sql.NullString
	if err := db.QueryRow(`SELECT team FROM "`+table+`" WHERE id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func set(xs ...string) string {
	ys := append([]string(nil), xs...)
	sort.Strings(ys)
	return strings.Join(ys, ",")
}

// createFor is Everyone.CreateFor as the design note describes it: on a
// team-scoped table it answers ErrNoTeam with a grant that allows nothing.
// The adapter reports that answer as an error whichever way the
// implementation surfaces it (a second return value, or Team and Owner
// refusing).
func createFor(e ownership.Everyone, table, owner string) (ownership.Grant, error) {
	g := e.CreateFor(owner)
	if _, err := g.Team(table); err != nil {
		return g, err
	}
	return g, nil
}

// createForTeam is Everyone.CreateForTeam, adapted in the same way.
func createForTeam(e ownership.Everyone, table, owner, team string) (ownership.Grant, error) {
	g := e.CreateForTeam(owner, team)
	if _, err := g.Team(table); err != nil {
		return g, err
	}
	return g, nil
}

// noIdentity is a request with nobody signed in: a public route's context.
func noIdentity() context.Context { return context.Background() }
