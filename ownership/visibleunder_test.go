package ownership

// Reviewer's tests for VisibleUnder (issue #98), written from the design
// before the build: Visible's scope narrowed, inside the Scope's own
// condition, to the children of the one parent record a Check grant names.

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

const underManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
tenancy:
  label: Workspace
records:
  - table: requests
    label: Requests
    owner: author_email
    tenant: workspace
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
    tenant: workspace
  - table: notes
    label: Internal notes
    child_of: requests
    parent: request_id
    tenant: workspace
    read: role:admin
    change: role:admin
  - table: replies
    label: Replies
    owner: author_email
    child_of: comments
    parent: comment_id
    tenant: workspace
    read: private
    change: private
  - table: resources
    label: Resources
    owner: author_email
    tenant: workspace
    read: private
    change: private
`

// Requests 1 and 2 are the owner's and the peer's in ws-a, 3 the owner's
// address in ws-b. Comment n sits under request n; notes 1 and 2 under
// requests 1 and 2. Replies 1 and 2 sit under comment 1, the owner's and
// the peer's. Resource 1 is the owner's in ws-a.
const underSchema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, workspace TEXT, body TEXT NOT NULL);
CREATE TABLE notes (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, workspace TEXT, body TEXT NOT NULL);
CREATE TABLE replies (id INTEGER PRIMARY KEY, comment_id INTEGER NOT NULL REFERENCES comments(id) ON DELETE CASCADE, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL);
CREATE TABLE resources (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL);
INSERT INTO requests(id, author_email, workspace, body) VALUES (1, 'owner@example.org', 'ws-a', 'r1'), (2, 'peer@example.org', 'ws-a', 'r2'), (3, 'owner@example.org', 'ws-b', 'r3');
INSERT INTO comments(id, request_id, workspace, body) VALUES (1, 1, 'ws-a', 'c1'), (2, 2, 'ws-a', 'c2'), (3, 3, 'ws-b', 'c3');
INSERT INTO notes(id, request_id, workspace, body) VALUES (1, 1, 'ws-a', 'n1'), (2, 2, 'ws-a', 'n2');
INSERT INTO replies(id, comment_id, author_email, workspace, body) VALUES (1, 1, 'owner@example.org', 'ws-a', 'x1'), (2, 1, 'peer@example.org', 'ws-a', 'x2');
INSERT INTO resources(id, author_email, workspace, body) VALUES (1, 'owner@example.org', 'ws-a', 'res1');
`

func underSetup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	tenancyEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(underSchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(underManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func mustCheck(t *testing.T, p *Policy, ctx context.Context, table string, id any, a Action) Grant {
	t.Helper()
	g, err := p.Check(ctx, table, id, a)
	if err != nil {
		t.Fatalf("Check %s %v %v: %v", table, id, a, err)
	}
	return g
}

// underKeys lists the keys a VisibleUnder scope admits, with nothing but
// the scope's own condition in the WHERE clause.
func underKeys(t *testing.T, p *Policy, db *sql.DB, ctx context.Context, table string, parent Grant) string {
	t.Helper()
	sc, err := p.VisibleUnder(ctx, table, parent)
	if err != nil {
		t.Fatalf("VisibleUnder %s: %v", table, err)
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

// The scope's own condition confines the children to the granted parent,
// so a query that adds nothing reads no other parent's children.
func TestVisibleUnderConfinesToTheParent(t *testing.T) {
	p, db := underSetup(t)
	for _, c := range []struct {
		name   string
		ctx    context.Context
		parent any
		a      Action
		want   string
	}{
		{"owner reads under own request", as(ownerA), 1, Read, "1"},
		{"owner edits under own request", as(ownerA), 1, Edit, "1"},
		{"admin reads under request 1", as(adminA), 1, Read, "1"},
		{"admin reads under request 2", as(adminA), 2, Read, "2"},
		{"admin edits under request 2", as(adminA), 2, Edit, "2"},
		{"owner in ws-b under request 3", as(ownerB), 3, Read, "3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := mustCheck(t, p, c.ctx, "requests", c.parent, c.a)
			if got := underKeys(t, p, db, c.ctx, "comments", g); got != c.want {
				t.Errorf("comments %q, want %q", got, c.want)
			}
		})
	}
}

// The child's own rule still applies under the parent: only administrators
// read the notes, and only an author reads their replies.
func TestVisibleUnderKeepsTheChildsRule(t *testing.T) {
	p, db := underSetup(t)
	g := mustCheck(t, p, as(ownerA), "requests", 1, Read)
	if got := underKeys(t, p, db, as(ownerA), "notes", g); got != "" {
		t.Errorf("the owner reads notes %q under their request; notes are for administrators", got)
	}
	ga := mustCheck(t, p, as(adminA), "requests", 1, Read)
	if got := underKeys(t, p, db, as(adminA), "notes", ga); got != "1" {
		t.Errorf("the administrator reads notes %q, want 1", got)
	}
	gc := mustCheck(t, p, as(ownerA), "comments", 1, Read)
	if got := underKeys(t, p, db, as(ownerA), "replies", gc); got != "1" {
		t.Errorf("the owner reads replies %q under comment 1, want only their own, 1", got)
	}
}

// A grant replayed by someone else confers nothing: the scope is decided for
// the person signed in now, not the one the grant was checked for.
func TestVisibleUnderReplayedGrant(t *testing.T) {
	p, db := underSetup(t)
	gOwner := mustCheck(t, p, as(ownerA), "requests", 1, Read)
	gAdmin := mustCheck(t, p, as(adminA), "requests", 1, Read)
	for _, c := range []struct {
		name string
		ctx  context.Context
		g    Grant
	}{
		{"a peer in the same tenant with the owner's grant", as(peerA), gOwner},
		{"the same address in another tenant", as(ownerB), gOwner},
		{"an administrator in another tenant", as(adminB), gAdmin},
		{"a person with no tenant", as(noTenant), gAdmin},
		{"nobody signed in", context.Background(), gOwner},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc, err := p.VisibleUnder(c.ctx, "comments", c.g)
			if err != nil {
				return // refusing is also right
			}
			cond, args, err := sc.Where("comments")
			if err != nil {
				return
			}
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM comments WHERE `+cond, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Errorf("the replayed grant read %d comments", n)
			}
		})
	}
}

// Only a Check grant (Read or Edit) on the child's own parent counts.
func TestVisibleUnderRefusesOtherGrants(t *testing.T) {
	p, _ := underSetup(t)
	ctx := as(adminA)
	every := Unrestricted("requests", "The reviewer's test of VisibleUnder refusing an Unrestricted grant")
	create, err := p.Create(ctx, "requests")
	if err != nil {
		t.Fatal(err)
	}
	under, err := p.CreateUnder(ctx, "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		table string
		g     Grant
	}{
		{"the zero Grant", "comments", Grant{}},
		{"an Unrestricted grant", "comments", every.Grant(1, Read)},
		{"an Unrestricted grant in a tenant", "comments", every.GrantIn(1, Read, "ws-a")},
		{"a Create grant", "comments", create},
		{"a CreateUnder grant", "replies", under},
		{"a grant on another table", "comments", mustCheck(t, p, as(ownerA), "resources", 1, Read)},
		{"a grant on a sibling child", "comments", mustCheck(t, p, ctx, "notes", 1, Read)},
		{"a grant on the child itself", "comments", mustCheck(t, p, ctx, "comments", 1, Read)},
		{"a grant on the grandparent", "replies", mustCheck(t, p, ctx, "requests", 1, Read)},
		{"a table that is not a child", "requests", mustCheck(t, p, ctx, "requests", 1, Read)},
		{"another table that is not a child", "resources", mustCheck(t, p, ctx, "requests", 1, Read)},
		{"an undeclared table", "archive", mustCheck(t, p, ctx, "requests", 1, Read)},
	} {
		t.Run(c.name, func(t *testing.T) {
			sc, err := p.VisibleUnder(ctx, c.table, c.g)
			if err == nil {
				t.Errorf("VisibleUnder %s accepted %s", c.table, c.name)
			}
			if _, _, werr := sc.Where(c.table); werr == nil {
				t.Errorf("the refused scope still gives a condition")
			}
		})
	}
}

// The scope is a Scope for the child table only, and keeps Visible's alias
// rules: no other table's name, and not a parent's name as the alias.
func TestVisibleUnderScopeIsForTheChild(t *testing.T) {
	p, db := underSetup(t)
	g := mustCheck(t, p, as(ownerA), "requests", 1, Read)
	sc, err := p.VisibleUnder(as(ownerA), "comments", g)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sc.Where("requests"); !errors.Is(err, ErrNoGrant) {
		t.Errorf("the comments scope gave a condition for requests: %v", err)
	}
	if _, _, err := sc.WhereAs("comments", "requests"); err == nil {
		t.Error("the alias requests, the parent's name, was accepted")
	}
	cond, args, err := sc.WhereAs("comments", "c")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM comments c WHERE `+cond, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("under an alias the scope read %d comments, want 1", n)
	}
}

// A child row whose tenant differs from its parent's stays out of reach
// under the parent, as it does under Visible.
func TestVisibleUnderOddTenantChild(t *testing.T) {
	p, db := underSetup(t)
	if _, err := db.Exec(`INSERT INTO comments(id, request_id, workspace, body) VALUES (9, 1, 'ws-b', 'odd')`); err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{as(ownerA), as(adminA)} {
		g := mustCheck(t, p, ctx, "requests", 1, Read)
		if got := underKeys(t, p, db, ctx, "comments", g); got != "1" {
			t.Errorf("comments under request 1: %q, want 1", got)
		}
	}
}
