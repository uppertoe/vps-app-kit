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

const flagManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: moderator
    label: Moderator
records:
  - table: recipes
    label: Recipes
    owner: author_email
    read: private
    change: private
    read_flag: shared
    reason: A recipe its author has shared is open to everyone who uses the app
  - table: suggestions
    label: Suggestions
    read: role:moderator
    change: role:moderator
    read_flag: published
    reason: A suggestion a moderator has published is open to everyone
`

// Recipes: 1 owner's private, 2 owner's shared, 3 peer's private, 4 peer's
// shared, 5 peer's with the flag NULL, 6 peer's with the flag '1' as text.
// Suggestions: 1 unpublished, 2 published.
func flagSetup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`
CREATE TABLE recipes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, shared, body TEXT NOT NULL);
INSERT INTO recipes(author_email, shared, body) VALUES
  ('owner@example.org', 0, 'r1'), ('owner@example.org', 1, 'r2'),
  ('peer@example.org', 0, 'r3'), ('peer@example.org', 1, 'r4'),
  ('peer@example.org', NULL, 'r5'), ('peer@example.org', 'yes', 'r6');
CREATE TABLE suggestions (id INTEGER PRIMARY KEY, published INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL);
INSERT INTO suggestions(published, body) VALUES (0, 's1'), (1, 's2');`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(flagManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func TestReadFlagWidensReadingOnly(t *testing.T) {
	p, db := flagSetup(t)
	moderator := owner
	moderator.Roles = []string{"user", "moderator"}
	for _, c := range []struct {
		name  string
		ctx   context.Context
		table string
		want  string
	}{
		{"owner", as(owner), "recipes", "r1,r2,r4"},
		{"peer", as(peer), "recipes", "r2,r3,r4,r5,r6"},
		{"network", as(network), "recipes", "r2,r4"},
		{"card", as(card), "recipes", "r2,r4"},
		{"nobody", context.Background(), "recipes", "r2,r4"},
		{"a person without the role", as(owner), "suggestions", "s2"},
		{"nobody", context.Background(), "suggestions", "s2"},
		{"the moderator", as(moderator), "suggestions", "s1,s2"},
	} {
		got := strings.Join(list(t, db, p, c.ctx, c.table), ",")
		if got != c.want {
			t.Errorf("%s lists %s: %q, want %q", c.name, c.table, got, c.want)
		}
	}
	for _, c := range []struct {
		name string
		ctx  context.Context
		id   int64
		a    Action
		ok   bool
	}{
		{"owner reads peer's shared recipe", as(owner), 4, Read, true},
		{"owner reads peer's private recipe", as(owner), 3, Read, false},
		{"owner reads a NULL flag", as(owner), 5, Read, false},
		{"owner reads a text flag", as(owner), 6, Read, false},
		{"nobody reads a shared recipe", context.Background(), 2, Read, true},
		{"owner edits peer's shared recipe", as(owner), 4, Edit, false},
		{"card edits a shared recipe", as(card), 2, Edit, false},
		{"owner edits own shared recipe", as(owner), 2, Edit, true},
	} {
		_, err := p.Check(c.ctx, "recipes", c.id, c.a)
		if c.ok && err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
		}
		if !c.ok && !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", c.name, err)
		}
	}
	if _, err := p.Check(context.Background(), "suggestions", int64(2), Edit); !errors.Is(err, ErrNotFound) {
		t.Errorf("a visitor could change a published suggestion: %v", err)
	}
	if _, err := p.Create(context.Background(), "recipes"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a visitor could add to a flagged table: %v", err)
	}
}

func TestReadFlagManifest(t *testing.T) {
	base := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nrecords:\n"
	for name, rec := range map[string]string{
		"no reason":   "  - {table: t, label: T, owner: o, read: private, change: private, read_flag: shared}\n",
		"public read": "  - {table: t, label: T, owner: o, read: public, change: private, read_flag: shared, reason: r}\n",
		"the owner":   "  - {table: t, label: T, owner: o, read: private, change: private, read_flag: o, reason: r}\n",
		"the id":      "  - {table: t, label: T, owner: o, read: private, change: private, read_flag: id, reason: r}\n",
		"quoted":      "  - {table: t, label: T, owner: o, read: private, change: private, read_flag: 'x\"', reason: r}\n",
	} {
		if _, err := manifest.Parse([]byte(base + rec)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The column must exist.
	_, db := flagSetup(t)
	m, err := manifest.Parse([]byte(base + "  - {table: recipes, label: R, owner: author_email, read: private, change: private, read_flag: public_now, reason: r}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "recipes.public_now") {
		t.Errorf("New accepted a missing flag column: %v", err)
	}
}

func TestReadFlagPage(t *testing.T) {
	resetRegistry(t)
	m, err := manifest.Parse([]byte(flagManifest))
	if err != nil {
		t.Fatal(err)
	}
	page := Page(m)
	for _, want := range []string{
		"| Recipes (`recipes`) | Only the person who added the record, and everyone who can open the page once the record's `shared` column is set | Only the person who added the record |",
		"| Suggestions | A suggestion a moderator has published is open to everyone |",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
}
