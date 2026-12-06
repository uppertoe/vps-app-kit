package ownership

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

const boxManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: moderator
    label: Moderator
records:
  - table: suggestions
    label: Suggestions
    owner: sent_by
    read: role:moderator
    change: role:moderator
    create: public
    reason: Anyone who opens the page may send a suggestion, signed in or not
  - table: tips
    label: Tips
    read: role:moderator
    change: role:moderator
    create: managed:moderator
`

func boxPolicy(t *testing.T) *Policy {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE suggestions (id INTEGER PRIMARY KEY, sent_by TEXT NOT NULL DEFAULT '', body TEXT NOT NULL);
CREATE TABLE tips (id INTEGER PRIMARY KEY, body TEXT NOT NULL);
INSERT INTO suggestions(sent_by, body) VALUES ('owner@example.org', 'mine');`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(boxManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCreateModeAdmitsVisitors(t *testing.T) {
	p := boxPolicy(t)
	moderator := gateway.Identity{Email: "mod@example.org", Roles: []string{"user", "moderator"}}
	for _, c := range []struct {
		name  string
		ctx   context.Context
		owner string
	}{
		{"a visitor", context.Background(), ""},
		{"the network", as(network), ""},
		{"a card", as(card), ""},
		{"a signed-in person", as(owner), "owner@example.org"},
	} {
		g, err := p.Create(c.ctx, "suggestions")
		if err != nil {
			t.Errorf("%s could not send a suggestion: %v", c.name, err)
			continue
		}
		if o, err := g.Owner("suggestions"); err != nil || o != c.owner {
			t.Errorf("%s: owner %q (%v), want %q", c.name, o, err, c.owner)
		}
	}
	// The create mode opens adding only: the sender cannot read or change
	// even their own suggestion.
	for _, a := range []Action{Read, Edit} {
		if _, err := p.Check(as(owner), "suggestions", int64(1), a); !errors.Is(err, ErrNotFound) {
			t.Errorf("the sender could %v their suggestion: %v", a, err)
		}
		if _, err := p.Check(as(moderator), "suggestions", int64(1), a); err != nil {
			t.Errorf("the moderator could not %v a suggestion: %v", a, err)
		}
	}
	if s, _ := p.Visible(as(owner), "suggestions"); s.cond != "0" {
		t.Errorf("the sender sees suggestions: %q", s.cond)
	}
	// managed:<role> for adding means any signed-in person.
	if _, err := p.Create(as(owner), "tips"); err != nil {
		t.Errorf("a signed-in person could not add a tip: %v", err)
	}
	if _, err := p.Create(context.Background(), "tips"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a visitor added a tip: %v", err)
	}
}

func TestCreateModeManifest(t *testing.T) {
	base := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nrecords:\n"
	for name, rec := range map[string]string{
		"no reason": "  - {table: t, label: T, read: role:user, change: role:user, create: public}\n",
		"bad mode":  "  - {table: t, label: T, read: role:user, change: role:user, create: anyone}\n",
	} {
		if _, err := manifest.Parse([]byte(base + rec)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	m, err := manifest.Parse([]byte(boxManifest))
	if err != nil {
		t.Fatal(err)
	}
	resetRegistry(t)
	page := Page(m)
	for _, want := range []string{
		"| Records | Who can read them | Who can change them | Who can add them |",
		"| Suggestions (`suggestions`) | Everyone who holds the Moderator role | Everyone who holds the Moderator role | Everyone who can open the page |",
		"| Tips (`tips`) | Everyone who holds the Moderator role | Everyone who holds the Moderator role | Everyone who is signed in |",
		"| Suggestions | Anyone who opens the page may send a suggestion, signed in or not |",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "Reading across everyone's records\n\nThe app's code reads") {
		t.Error("the page files anonymous sending as reading across everyone's records")
	}
}

func TestCreateForNeedsAnOwner(t *testing.T) {
	p, _ := setup(t)
	resetRegistry(t)
	e := Unrestricted("drafts", "Test")
	for _, bad := range []string{"", "  ", "a b@example.org", "x\n@example.org", "x\x00@example.org"} {
		g, err := p.CreateFor(e, bad)
		if !errors.Is(err, ErrNoGrant) {
			t.Errorf("CreateFor(%q): %v, want ErrNoGrant", bad, err)
		}
		if _, err := g.Owner("drafts"); !errors.Is(err, ErrNoGrant) {
			t.Errorf("CreateFor(%q) gave a usable grant", bad)
		}
	}
	g, err := p.CreateFor(e, " Owner@Example.org ")
	if err != nil {
		t.Fatal(err)
	}
	if o, err := g.Owner("drafts"); err != nil || o != "owner@example.org" {
		t.Errorf("CreateFor of a real address: %q, %v", o, err)
	}
	if tn, err := g.Tenant("drafts"); err != nil || tn != "" {
		t.Errorf("Tenant on a table without tenancy: %q, %v", tn, err)
	}
	if _, err := p.CreateFor(Unrestricted("undeclared", "Test"), "a@example.org"); !errors.Is(err, ErrUndeclared) {
		t.Errorf("CreateFor on an undeclared table: %v, want ErrUndeclared", err)
	}
}
