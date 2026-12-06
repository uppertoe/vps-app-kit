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

const childManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
records:
  - table: requests
    label: Requests
    owner: requester_email
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
  - table: notes
    label: Internal notes
    child_of: requests
    parent: request_id
    read: role:admin
    change: role:admin
  - table: replies
    label: Replies to comments
    owner: author_email
    child_of: comments
    parent: comment_id
    read: private
    change: private
`

const childSchema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, requester_email TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, body TEXT NOT NULL);
CREATE TABLE notes (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests, body TEXT NOT NULL);
CREATE TABLE replies (id INTEGER PRIMARY KEY, comment_id INTEGER NOT NULL REFERENCES comments(id) ON DELETE CASCADE, author_email TEXT NOT NULL, body TEXT NOT NULL);
INSERT INTO requests(id, requester_email, body) VALUES (1, 'owner@example.org', 'r1'), (2, 'peer@example.org', 'r2');
INSERT INTO comments(id, request_id, body) VALUES (1, 1, 'c1'), (2, 2, 'c2');
INSERT INTO notes(id, request_id, body) VALUES (1, 1, 'n1'), (2, 2, 'n2');
INSERT INTO replies(id, comment_id, author_email, body) VALUES (1, 1, 'owner@example.org', 'x1'), (2, 2, 'peer@example.org', 'x2'), (3, 1, 'admin@example.org', 'x3');
`

// Requests 1 and 2 are the owner's and the peer's; comment and note n sit
// under request n; reply 1 is the owner's under comment 1, reply 2 the
// peer's under comment 2, and reply 3 the administrator's under comment 1.
func childSetup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(childSchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(childManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func TestChildCheck(t *testing.T) {
	p, _ := childSetup(t)
	for _, c := range []struct {
		name  string
		ctx   context.Context
		table string
		id    any
		a     Action
		ok    bool
	}{
		{"the owner reads a comment on their request", as(owner), "comments", 1, Read, true},
		{"the owner edits a comment on their request", as(owner), "comments", 1, Edit, true},
		{"the owner reads a comment on another's request", as(owner), "comments", 2, Read, false},
		{"the peer edits a comment on the owner's request", as(peer), "comments", 1, Edit, false},
		{"an administrator reads any comment", as(admin), "comments", 2, Read, true},
		{"the network reads a comment", as(network), "comments", 1, Read, false},
		{"a card reads a comment", as(card), "comments", 1, Read, false},
		{"a visitor reads a comment", context.Background(), "comments", 1, Read, false},
		{"the owner reads a note on their own request", as(owner), "notes", 1, Read, false},
		{"an administrator reads a note", as(admin), "notes", 2, Read, true},
		{"the owner reads their reply", as(owner), "replies", 1, Read, true},
		{"the owner reads the administrator's reply on their request", as(owner), "replies", 3, Read, false},
		{"the administrator reads their reply on the owner's request", as(admin), "replies", 3, Read, true},
		{"the administrator reads the owner's reply", as(admin), "replies", 1, Read, false},
		{"the owner reads a missing comment", as(owner), "comments", 99, Read, false},
	} {
		_, err := p.Check(c.ctx, c.table, c.id, c.a)
		if c.ok && err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
		}
		if !c.ok && !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", c.name, err)
		}
	}
}

// A grandchild whose parent's parent passes to someone else is refused in
// the statement that changes it.
func TestChildWhereFollowsTheParent(t *testing.T) {
	p, db := childSetup(t)
	g, err := p.Check(as(owner), "replies", 1, Edit)
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err := g.Where("replies", Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE requests SET requester_email = 'peer@example.org' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	err = Changed(db.Exec(`UPDATE replies SET body = 'changed' WHERE `+cond, args...))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("a reply under a request that changed hands was changed: %v", err)
	}
}

func TestChildVisible(t *testing.T) {
	p, db := childSetup(t)
	for _, c := range []struct {
		ctx   context.Context
		table string
		want  string
	}{
		{as(owner), "comments", "c1"},
		{as(peer), "comments", "c2"},
		{as(admin), "comments", "c1 c2"},
		{as(owner), "notes", ""},
		{as(admin), "notes", "n1 n2"},
		{as(owner), "replies", "x1"},
		{as(admin), "replies", "x3"},
		{as(network), "comments", ""},
	} {
		if got := strings.Join(list(t, db, p, c.ctx, c.table), " "); got != c.want {
			t.Errorf("%s: %q, want %q", c.table, got, c.want)
		}
	}
}

func TestCreateUnder(t *testing.T) {
	p, db := childSetup(t)
	if _, err := p.Create(as(owner), "comments"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Create on a child table: %v, want an error naming CreateUnder", err)
	}
	if _, err := p.CreateUnder(as(owner), "requests", 1); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("CreateUnder on a table that is not a child: %v", err)
	}
	for _, c := range []struct {
		name   string
		ctx    context.Context
		table  string
		parent any
		ok     bool
		key    int64
	}{
		{"the owner comments on their request", as(owner), "comments", "1", true, 1},
		{"the peer comments on the owner's request", as(peer), "comments", 1, false, 0},
		{"an administrator comments on any request", as(admin), "comments", 2, true, 2},
		{"the owner adds a note", as(owner), "notes", 1, false, 0},
		{"an administrator adds a note", as(admin), "notes", 1, true, 1},
		{"a visitor comments", context.Background(), "comments", 1, false, 0},
		{"the owner comments on a missing request", as(owner), "comments", 99, false, 0},
		{"the owner replies under their comment", as(owner), "replies", 1, true, 1},
		{"the owner replies under the peer's comment", as(owner), "replies", 2, false, 0},
	} {
		g, err := p.CreateUnder(c.ctx, c.table, c.parent)
		if !c.ok {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
			continue
		}
		key, err := g.Parent(c.table)
		if err != nil || key != c.key {
			t.Errorf("%s: Parent %v (%T), %v", c.name, key, key, err)
		}
		if _, err := g.Parent("requests"); err == nil {
			t.Errorf("%s: Parent answered for another table", c.name)
		}
	}
	// The statement that adds the record checks the parent again.
	g, err := p.CreateUnder(as(owner), "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE requests SET requester_email = 'peer@example.org' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	err = Changed(db.Exec(`INSERT INTO comments(request_id, body) SELECT requests.id, ? FROM requests WHERE `+under, append([]any{"late"}, args...)...))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("a comment was added under a request that changed hands: %v", err)
	}
	if _, err := (Grant{}).Parent("comments"); !errors.Is(err, ErrNoGrant) {
		t.Errorf("the zero Grant's Parent: %v", err)
	}
	if _, err := p.Create(as(owner), "requests"); err != nil {
		t.Fatal(err)
	}
}

func TestChildManifestErrors(t *testing.T) {
	base := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nrecords:\n" +
		"  - {table: requests, label: Requests, owner: e, read: private, change: private}\n"
	for name, rec := range map[string]string{
		"no parent column":   "  - {table: comments, label: Comments, child_of: requests}\n",
		"undeclared parent":  "  - {table: comments, label: Comments, child_of: missing, parent: missing_id}\n",
		"itself":             "  - {table: comments, label: Comments, child_of: comments, parent: comment_id}\n",
		"parent without kin": "  - {table: comments, label: Comments, parent: request_id, read: public, change: public, reason: x}\n",
		"read flag":          "  - {table: comments, label: Comments, child_of: requests, parent: request_id, read_flag: shared, reason: x}\n",
		"loop": "  - {table: a, label: A, child_of: b, parent: b_id}\n" +
			"  - {table: b, label: B, child_of: a, parent: a_id}\n",
		"bad mode": "  - {table: comments, label: Comments, child_of: requests, parent: request_id, read: everyone}\n",
	} {
		if _, err := manifest.Parse([]byte(base + rec)); err == nil {
			t.Errorf("%s: the manifest was accepted", name)
		}
	}
	if _, err := manifest.Parse([]byte(base + "  - {table: comments, label: Comments, child_of: requests, parent: request_id}\n")); err != nil {
		t.Errorf("a child with no modes of its own: %v", err)
	}
}

// A statement that gives the table another name uses WhereAs, and an alias
// that would be read as a parent table is refused.
func TestAliases(t *testing.T) {
	p, db := childSetup(t)
	s, err := p.Visible(as(owner), "comments")
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err := s.WhereAs("comments", "c")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM comments c JOIN requests r ON r.id = c.request_id WHERE `+cond, args...).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the aliased list counted %d: %v", n, err)
	}
	if _, _, err := s.WhereAs("comments", "requests"); err == nil {
		t.Error("an alias that names the parent table was accepted")
	}
	if _, _, err := s.WhereAs("comments", `c"; DROP TABLE x; --`); err == nil {
		t.Error("an alias that is not a plain name was accepted")
	}
	g, err := p.Check(as(owner), "requests", 1, Edit)
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err = g.WhereAs("requests", Edit, "r")
	if err != nil {
		t.Fatal(err)
	}
	if err := Changed(db.Exec(`UPDATE requests AS r SET body = 'changed' WHERE `+cond, args...)); err != nil {
		t.Fatalf("the aliased change: %v", err)
	}
	// Where on its own still names the table.
	cond, _, _ = g.Where("requests", Edit)
	if !strings.HasPrefix(cond, `"requests"."id" = ?`) {
		t.Errorf("Where: %s", cond)
	}
}

func TestChildPage(t *testing.T) {
	m, _ := manifest.Parse([]byte(childManifest))
	page := Page(m)
	for _, want := range []string{
		"| Comments (`comments`) | Everyone who can read its request | Everyone who can change its request |",
		"| Internal notes (`notes`) | Everyone who holds the Administrator role, if they can also read its request | Everyone who holds the Administrator role, if they can also change its request |",
		"| Replies to comments (`replies`) | Only the person who added the record, if they can also read its comment |",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
}

// A child table whose parent column does not reference the parent's key is
// refused, because SQLite reuses a deleted record's key.
func TestChildNeedsAForeignKey(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(strings.Replace(childSchema, "REFERENCES requests(id) ON DELETE CASCADE", "", 1)); err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Parse([]byte(childManifest))
	_, err = New(context.Background(), db, m)
	if err == nil || !strings.Contains(err.Error(), "comments.request_id must reference requests(id)") {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), "notes.") {
		t.Errorf("a bare REFERENCES requests was refused: %v", err)
	}
}

func TestCreateUnderFor(t *testing.T) {
	resetRegistry(t)
	everyone := Unrestricted("comments", "A job adds a comment when a request is resolved")
	p, db := childSetup(t)
	_ = p
	g := everyone.CreateUnderFor(int64(1), "")
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	if err := Changed(db.Exec(`INSERT INTO comments(request_id, body) SELECT requests.id, 'job' FROM requests WHERE `+under, args...)); err != nil {
		t.Fatal(err)
	}
	if err := Changed(func() (sql.Result, error) {
		u, a, _ := everyone.CreateUnderFor(int64(99), "").Under("comments")
		return db.Exec(`INSERT INTO comments(request_id, body) SELECT requests.id, 'job' FROM requests WHERE `+u, a...)
	}()); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing parent: %v", err)
	}
	if g := Unrestricted("requests", "Not a child").CreateUnderFor(1, ""); g.table != "" {
		t.Error("CreateUnderFor on a table that is not a child gave a Grant")
	}
	if _, err := everyone.CreateFor("a@example.org").Parent("comments"); !errors.Is(err, ErrNoGrant) {
		t.Errorf("CreateFor on a child table gave a parent: %v", err)
	}
}

func TestSingular(t *testing.T) {
	for label, want := range map[string]string{
		"Requests": "request", "Diary entries": "diary entry", "Internal notes": "internal note",
		"Classes": "class", "Boxes": "box", "Batches": "batch", "Access": "access", "CPD records": "CPD record", "Staff": "staff",
	} {
		if got := (manifest.Record{Label: label}).Singular(); got != want {
			t.Errorf("%q: %q, want %q", label, got, want)
		}
	}
	if got := (manifest.Record{Label: "People", LabelSingular: "person"}).Singular(); got != "person" {
		t.Errorf("label_singular: %q", got)
	}
}
