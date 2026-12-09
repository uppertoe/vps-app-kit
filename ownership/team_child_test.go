package ownership

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// A team-scoped app with a child table that keeps its own team column, and a
// table whose records an administrator adds for someone else.
const teamChildManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
teams:
  label: Team
records:
  - table: requests
    label: Requests
    owner: author_email
    team: team
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
    team: team
  - table: loans
    label: Loans
    owner: borrower_email
    team: team
    read: managed:admin
    change: role:admin
    create: on_behalf:admin
    recorded_by: lent_by
`

const teamChildSchema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT, body TEXT NOT NULL);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, team TEXT, body TEXT NOT NULL);
CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, lent_by TEXT NOT NULL, team TEXT, body TEXT NOT NULL);
INSERT INTO requests(id, author_email, team, body) VALUES (1, 'owner@example.org', 'ws-a', 'a'), (2, 'owner@example.org', 'ws-b', 'b');
-- Comment 3 is inconsistent on purpose: its team differs from its parent's.
INSERT INTO comments(id, request_id, team, body) VALUES (1, 1, 'ws-a', 'c-a'), (2, 2, 'ws-b', 'c-b'), (3, 1, 'ws-b', 'c-odd');
`

func teamChildSetup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	teamsEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(teamChildSchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(teamChildManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func visibleKeys(t *testing.T, p *Policy, db *sql.DB, ctx context.Context, table string) string {
	t.Helper()
	sc, err := p.Visible(ctx, table)
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err := sc.Where(table)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT id FROM "`+table+`" WHERE `+cond+` ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		out = append(out, id)
	}
	return strings.Join(out, ",")
}

// A child record is reached only in its own team and its parent's: a
// child whose team differs from its parent's is reached by nobody.
func TestTeamChildConfined(t *testing.T) {
	p, db := teamChildSetup(t)
	if got := visibleKeys(t, p, db, as(adminA), "comments"); got != "1" {
		t.Errorf("admin in ws-a sees comments %q, want 1", got)
	}
	if got := visibleKeys(t, p, db, as(adminB), "comments"); got != "2" {
		t.Errorf("admin in ws-b sees comments %q, want 2", got)
	}
	for _, who := range []context.Context{as(adminA), as(adminB), as(ownerA), as(ownerB)} {
		for _, a := range []Action{Read, Edit} {
			if _, err := p.Check(who, "comments", 3, a); !errors.Is(err, ErrNotFound) {
				t.Errorf("comment 3, whose team differs from its parent's, %v: %v", a, err)
			}
		}
	}
	if _, err := p.Check(as(adminB), "comments", 1, Read); !errors.Is(err, ErrNotFound) {
		t.Errorf("another team's admin read a comment: %v", err)
	}
	if got := visibleKeys(t, p, db, as(noTeam), "comments"); got != "" {
		t.Errorf("a person with no team sees comments %q", got)
	}
}

// CreateUnder refuses a parent in another team with ErrNotFound, and the
// grant stores the person's team, which is the parent's.
func TestTeamCreateUnder(t *testing.T) {
	p, db := teamChildSetup(t)
	if _, err := p.CreateUnder(as(adminB), "comments", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another team's admin added under request 1: %v", err)
	}
	if _, err := p.CreateUnder(as(noTeam), "comments", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a person with no team added under request 1: %v", err)
	}
	g, err := p.CreateUnder(as(ownerA), "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := g.Team("comments")
	if err != nil || tn != "ws-a" {
		t.Fatalf("Team = %q, %v", tn, err)
	}
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	// The parent moves to another team between the check and the insert.
	if _, err := db.Exec(`UPDATE requests SET team = 'ws-b' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	err = Changed(db.Exec(`INSERT INTO comments(request_id, team, body) SELECT requests.id, ?, 'late' FROM requests WHERE `+under, append([]any{tn}, args...)...))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("a comment was added under a request that moved team: %v", err)
	}
}

// Unrestricted's child grants carry a team only when given one, and Under
// then also checks that the parent is in that team.
func TestTeamCreateUnderFor(t *testing.T) {
	_, db := teamChildSetup(t)
	resetRegistry(t)
	every := Unrestricted("comments", "The test of a comment a job adds")
	if _, err := every.CreateUnderFor(1, "").Team("comments"); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("CreateUnderFor on a team-scoped child: %v, want ErrNoTeam", err)
	}
	if _, _, err := every.CreateUnderFor(1, "").Under("comments"); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("Under from CreateUnderFor on a team-scoped child: %v, want ErrNoTeam", err)
	}
	g := every.CreateUnderForTeam(1, "", "ws-b")
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	// Request 1 is in ws-a, so a grant for ws-b adds nothing under it.
	err = Changed(db.Exec(`INSERT INTO comments(request_id, team, body) SELECT requests.id, 'ws-b', 'x' FROM requests WHERE `+under, args...))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("a job added under another team's request: %v", err)
	}
	g = every.CreateUnderForTeam(1, "", "ws-a")
	under, args, _ = g.Under("comments")
	if err := Changed(db.Exec(`INSERT INTO comments(request_id, team, body) SELECT requests.id, 'ws-a', 'x' FROM requests WHERE `+under, args...)); err != nil {
		t.Fatalf("a job could not add under its own team's request: %v", err)
	}
}

// A record added for someone else stays in the team of the person who
// adds it, and a holder of the role in another team is refused before
// the address is read.
func TestTeamOnBehalf(t *testing.T) {
	p, _ := teamChildSetup(t)
	g, err := p.CreateOnBehalf(as(adminA), "loans", "owner-in-b@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if tn, err := g.Team("loans"); err != nil || tn != "ws-a" {
		t.Fatalf("Team = %q, %v; want ws-a", tn, err)
	}
	if _, err := p.CreateOnBehalf(as(noTeam), "loans", "not an address"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a holder with no team: %v, want ErrNotFound before the address is read", err)
	}
	if _, err := p.CreateOnBehalf(as(ownerB), "loans", "not an address"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a person without the role: %v, want ErrNotFound", err)
	}
}

// manifest.Parse refuses a child table without its own team column, and
// a team column that is the parent column.
func TestTeamChildNeedsItsOwnColumn(t *testing.T) {
	for _, bad := range []string{
		"    team: team\n", // removed below
		"    team: request_id\n",
	} {
		src := teamChildManifest
		if bad == "    team: team\n" {
			i := strings.Index(src, "  - table: comments")
			j := strings.Index(src, "  - table: loans")
			src = src[:i] + strings.Replace(src[i:j], bad, "", 1) + src[j:]
		} else {
			i := strings.Index(src, "  - table: comments")
			j := strings.Index(src, "  - table: loans")
			src = src[:i] + strings.Replace(src[i:j], "    team: team\n", bad, 1) + src[j:]
		}
		if _, err := manifest.Parse([]byte(src)); err == nil {
			t.Errorf("a child table with %q was accepted", strings.TrimSpace(bad))
		}
	}
}

// Unrestricted's ScopeIn and GrantIn reach one team's records and the
// baseline, never another team's, and GrantIn never changes the baseline.
func TestUnrestrictedInOneTeam(t *testing.T) {
	_, db := teamSetup(t)
	resetRegistry(t)
	e := Unrestricted("resources", "The test of a job's reads in one team")
	sc := e.ScopeIn("ws-a")
	cond, args, err := sc.Where("resources")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	rows, err := db.Query(`SELECT body FROM resources WHERE `+cond+` ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var b string
		_ = rows.Scan(&b)
		got = append(got, b)
	}
	rows.Close()
	if strings.Join(got, ",") != "baseline,a" {
		t.Fatalf("ScopeIn(ws-a) reached %v, want baseline and a", got)
	}
	if c, _, _ := e.ScopeIn("0100").Where("resources"); c != "0" {
		t.Fatalf("ScopeIn of a bad team: %q", c)
	}
	// Resource 1 is the baseline, 2 is ws-a's, 3 is ws-b's.
	for id, want := range map[int]bool{1: false, 2: true, 3: false} {
		w, args, err := e.GrantIn(id, Edit, "ws-a").Where("resources", Edit)
		if err != nil {
			t.Fatal(err)
		}
		err = Changed(db.Exec(`UPDATE resources SET body = body WHERE `+w, args...))
		if (err == nil) != want {
			t.Errorf("GrantIn(%d, Edit, ws-a): %v, want changed=%v", id, err, want)
		}
	}
}

// The records page of an app with teams carries the owner's approved
// wording (STRINGS.md); an app without teams shows none of it.
func TestTeamPage(t *testing.T) {
	m, err := manifest.Parse([]byte(teamManifest))
	if err != nil {
		t.Fatal(err)
	}
	page := Page(m)
	for _, want := range []string{
		"## Records kept apart for each team",
		"Every kind of record above belongs to one team. Nobody reaches the records of another team, whatever role they hold, except where the app reads across everyone's records, as listed below.",
		"These records also hold a shared baseline that every team can read and none can change: Resources.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the records page lacks %q", want)
		}
	}
	plain, err := manifest.Parse([]byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(Page(plain), "team") || strings.Contains(Page(plain), "kept apart") {
		t.Error("the records page of an app without teams mentions teams")
	}
}

// A comment in the CREATE statement cannot hide a collation: SQLite is
// asked, not the statement parsed.
func TestTeamCollationBehindComments(t *testing.T) {
	teamsEnv(t)
	for _, ddl := range []string{
		"CREATE TABLE requests (id INTEGER PRIMARY KEY, -- the request's key\n author_email TEXT NOT NULL, team TEXT COLLATE NOCASE, body TEXT NOT NULL)",
		"CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT /* team, opaque */ COLLATE NOCASE, body TEXT NOT NULL)",
		"CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT, body TEXT NOT NULL, CONSTRAINT c CHECK (1)); DROP TABLE requests; CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, \"team\" TEXT COLLATE RTRIM, body TEXT NOT NULL)",
	} {
		db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ddl + "; CREATE TABLE resources (id INTEGER PRIMARY KEY, team TEXT, body TEXT NOT NULL);"); err != nil {
			t.Fatal(err)
		}
		m, _ := manifest.Parse([]byte(teamManifest))
		if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "collation") {
			t.Errorf("%s: %v, want the collation refused", ddl, err)
		}
		var n int
		_ = db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND name LIKE 'kit_%'`).Scan(&n)
		if n != 0 {
			t.Errorf("the probe index was left behind")
		}
		db.Close()
	}
}
