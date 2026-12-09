package ownership

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

const testManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
  - name: reviewer
    label: Reviewer
  - name: ward
    label: Ward card
    card: true
records:
  - table: drafts
    label: Drafts
    owner: author_email
    read: private
    change: private
  - table: cases
    label: Cases
    owner: created_by
    read: managed:admin
    change: managed:admin
  - table: reviews
    label: Reviews
    owner: reviewer_email
    read: role:reviewer
    change: private
  - table: wardlist
    label: Ward list
    read: role:ward
    change: role:admin
  - table: notes
    label: Notes
    read: public
    change: public
    reason: Everyone who uses the app shares the notes
`

const schema = `
CREATE TABLE drafts (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE cases (id INTEGER PRIMARY KEY, created_by TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE reviews (id INTEGER PRIMARY KEY, reviewer_email TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE wardlist (id INTEGER PRIMARY KEY, body TEXT NOT NULL);
CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL);
`

func resetRegistry(t *testing.T) {
	t.Helper()
	regMu.Lock()
	saved := registry
	registry = nil
	regMu.Unlock()
	t.Cleanup(func() { regMu.Lock(); registry = saved; regMu.Unlock() })
}

func setup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"drafts", "cases", "reviews"} {
		col := map[string]string{"drafts": "author_email", "cases": "created_by", "reviews": "reviewer_email"}[tbl]
		for _, who := range []string{"owner@example.org", "peer@example.org"} {
			if _, err := db.Exec(`INSERT INTO `+tbl+`(`+col+`, body) VALUES (?, ?)`, who, tbl+" of "+who); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tbl := range []string{"wardlist", "notes"} {
		if _, err := db.Exec(`INSERT INTO ` + tbl + `(body) VALUES ('a'), ('b')`); err != nil {
			t.Fatal(err)
		}
	}
	m, err := manifest.Parse([]byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

var (
	owner    = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}}
	peer     = gateway.Identity{Email: "peer@example.org", Roles: []string{"user"}}
	admin    = gateway.Identity{Email: "admin@example.org", Roles: []string{"user", "admin"}}
	reviewer = gateway.Identity{Email: "rev@example.org", Roles: []string{"user", "reviewer"}}
	network  = gateway.Identity{Roles: []string{"user"}}
	card     = gateway.Identity{Card: "Ward 3", Roles: []string{"user"}}
	wardCard = gateway.Identity{Card: "Ward 3", Roles: []string{"ward"}}
	// A card whose one role is a person's role. The gateway never issues
	// one, but the check must not trust that.
	adminCard = gateway.Identity{Card: "Odd", Roles: []string{"admin"}}
)

func as(id gateway.Identity) context.Context {
	return verified.MarkPerson(verified.Mark(gateway.WithIdentity(context.Background(), id), id.Team), id.Email, id.Card, id.Roles)
}

// Record 1 is the owner's, record 2 the peer's, and record 99 does not exist.
func TestCheck(t *testing.T) {
	p, _ := setup(t)
	anon := context.Background()
	for _, c := range []struct {
		name  string
		ctx   context.Context
		table string
		id    any
		a     Action
		ok    bool
	}{
		{"owner reads own draft", as(owner), "drafts", int64(1), Read, true},
		{"owner edits own draft", as(owner), "drafts", 1, Edit, true},
		{"the key may come as the path's text", as(owner), "drafts", "1", Edit, true},
		{"owner reads peer's draft", as(owner), "drafts", 2, Read, false},
		{"owner edits peer's draft", as(owner), "drafts", 2, Edit, false},
		{"owner reads a missing draft", as(owner), "drafts", 99, Read, false},
		{"text that is not a key", as(owner), "drafts", "1 OR 1=1", Read, false},
		{"admin reads a private draft", as(admin), "drafts", 1, Read, false},
		{"network reads a private draft", as(network), "drafts", 1, Read, false},
		{"card reads a private draft", as(card), "drafts", 1, Read, false},
		{"nobody reads a private draft", anon, "drafts", 1, Read, false},
		{"admin reads a managed case", as(admin), "cases", 1, Read, true},
		{"admin edits a managed case", as(admin), "cases", 2, Edit, true},
		{"owner edits own case", as(owner), "cases", 1, Edit, true},
		{"peer edits owner's case", as(peer), "cases", 1, Edit, false},
		{"a card holding a person's role", as(adminCard), "cases", 1, Read, false},
		{"network reads a managed case", as(network), "cases", 1, Read, false},
		{"reviewer reads any review", as(reviewer), "reviews", 1, Read, true},
		{"reviewer edits another's review", as(reviewer), "reviews", 1, Edit, false},
		{"owner reads own review without the role", as(owner), "reviews", 1, Read, false},
		{"owner edits own review", as(owner), "reviews", 1, Edit, true},
		{"ward card reads the ward list", as(wardCard), "wardlist", 1, Read, true},
		{"user card reads the ward list", as(card), "wardlist", 1, Read, false},
		{"admin reads the ward list", as(admin), "wardlist", 1, Read, false},
		{"admin edits the ward list", as(admin), "wardlist", 1, Edit, true},
		{"ward card edits the ward list", as(wardCard), "wardlist", 1, Edit, false},
		{"nobody reads a public note", anon, "notes", 1, Read, true},
		{"network edits a public note", as(network), "notes", 2, Edit, true},
		{"a missing public note", as(owner), "notes", 99, Read, false},
	} {
		g, err := p.Check(c.ctx, c.table, c.id, c.a)
		if c.ok {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
				continue
			}
			if _, err := g.Record(c.table, c.a); err != nil {
				t.Errorf("%s: the grant does not open the record: %v", c.name, err)
			}
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: got %v, want ErrNotFound", c.name, err)
		}
	}
}

// Someone else's record and a missing one return the identical error value,
// so a handler cannot answer them differently.
func TestNotFoundIsOneAnswer(t *testing.T) {
	p, _ := setup(t)
	_, e1 := p.Check(as(owner), "drafts", 2, Read)
	_, e2 := p.Check(as(owner), "drafts", 99, Read)
	if e1 != e2 || e1 != ErrNotFound {
		t.Fatalf("another's record gives %v and a missing one %v", e1, e2)
	}
}

func TestGrantKeyComesFromTheDatabase(t *testing.T) {
	p, _ := setup(t)
	g, err := p.Check(as(owner), "drafts", "1", Edit)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := g.Record("drafts", Edit)
	if key != int64(1) {
		t.Fatalf("key %#v, want int64(1) as stored", key)
	}
}

func TestGrantIsForOneTableAndAction(t *testing.T) {
	p, _ := setup(t)
	g, err := p.Check(as(owner), "drafts", 1, Read)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		table string
		a     Action
	}{{"drafts", Edit}, {"cases", Read}, {"drafts", create}} {
		if _, err := g.Record(c.table, c.a); !errors.Is(err, ErrNoGrant) {
			t.Errorf("a read grant on drafts opened %s for %v", c.table, c.a)
		}
	}
	if _, err := g.Owner("drafts"); !errors.Is(err, ErrNoGrant) {
		t.Error("a read grant gave an owner for a new record")
	}
	var zero Grant
	if _, err := zero.Record("drafts", Read); !errors.Is(err, ErrNoGrant) {
		t.Error("the zero Grant opened a record")
	}
	if _, err := zero.Owner("drafts"); !errors.Is(err, ErrNoGrant) {
		t.Error("the zero Grant gave an owner")
	}
	if _, _, err := (Scope{}).Where("drafts"); !errors.Is(err, ErrNoGrant) {
		t.Error("the zero Scope gave a condition")
	}
}

func TestCreate(t *testing.T) {
	p, _ := setup(t)
	g, err := p.Create(as(owner), "drafts")
	if err != nil {
		t.Fatal(err)
	}
	if o, err := g.Owner("drafts"); err != nil || o != "owner@example.org" {
		t.Fatalf("owner %q %v", o, err)
	}
	if _, err := g.Record("drafts", Edit); !errors.Is(err, ErrNoGrant) {
		t.Error("a create grant opened an existing record")
	}
	for name, ctx := range map[string]context.Context{"network": as(network), "card": as(card), "nobody": context.Background()} {
		if _, err := p.Create(ctx, "drafts"); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s added a private record: %v", name, err)
		}
	}
	if _, err := p.Create(as(owner), "wardlist"); !errors.Is(err, ErrNotFound) {
		t.Error("a person without the role added to a role table")
	}
	if g, err := p.Create(as(network), "notes"); err != nil {
		t.Errorf("network could not add a public note: %v", err)
	} else if o, _ := g.Owner("notes"); o != "" {
		t.Errorf("an unnamed request has owner %q", o)
	}
}

func list(t *testing.T, db *sql.DB, p *Policy, ctx context.Context, table string) []string {
	t.Helper()
	s, err := p.Visible(ctx, table)
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err := s.Where(table)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT body FROM `+table+` WHERE `+cond+` ORDER BY id`, args...)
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
	return out
}

func TestVisible(t *testing.T) {
	p, db := setup(t)
	for _, c := range []struct {
		name  string
		ctx   context.Context
		table string
		want  string
	}{
		{"owner's drafts", as(owner), "drafts", "drafts of owner@example.org"},
		{"admin's drafts", as(admin), "drafts", ""},
		{"card's drafts", as(card), "drafts", ""},
		{"network's drafts", as(network), "drafts", ""},
		{"nobody's drafts", context.Background(), "drafts", ""},
		{"admin's cases", as(admin), "cases", "cases of owner@example.org,cases of peer@example.org"},
		{"peer's cases", as(peer), "cases", "cases of peer@example.org"},
		{"reviewer's reviews", as(reviewer), "reviews", "reviews of owner@example.org,reviews of peer@example.org"},
		{"owner's reviews without the role", as(owner), "reviews", ""},
		{"ward card's ward list", as(wardCard), "wardlist", "a,b"},
		{"nobody's notes", context.Background(), "notes", "a,b"},
	} {
		if got := strings.Join(list(t, db, p, c.ctx, c.table), ","); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	s, _ := p.Visible(as(owner), "drafts")
	if _, _, err := s.Where("cases"); !errors.Is(err, ErrNoGrant) {
		t.Error("a scope on drafts gave a condition for cases")
	}
}

func TestUndeclared(t *testing.T) {
	p, _ := setup(t)
	if _, err := p.Check(as(owner), "secrets", 1, Read); !errors.Is(err, ErrUndeclared) {
		t.Errorf("Check on an undeclared table: %v", err)
	}
	if _, err := p.Visible(as(owner), "secrets"); !errors.Is(err, ErrUndeclared) {
		t.Errorf("Visible on an undeclared table: %v", err)
	}
	if _, err := p.Create(as(owner), "secrets"); !errors.Is(err, ErrUndeclared) {
		t.Errorf("Create on an undeclared table: %v", err)
	}
	if _, err := p.Check(as(owner), "drafts", 1, create); err == nil {
		t.Error("Check took the create action")
	}
}

func TestNewChecksTheDatabase(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE drafts (id INTEGER PRIMARY KEY, owner TEXT)`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nrecords:\n  - table: drafts\n    label: Drafts\n    owner: author_email\n    read: private\n    change: private\n  - table: missing\n    label: Missing\n    read: public\n    change: public\n    reason: Shared\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(context.Background(), db, m)
	if err == nil || !strings.Contains(err.Error(), "drafts.author_email") || !strings.Contains(err.Error(), "no such table") {
		t.Fatalf("New: %v", err)
	}
}

func TestUnrestricted(t *testing.T) {
	resetRegistry(t)
	everyone := Unrestricted("drafts", "The weekly summary counts every draft")
	p, db := setup(t)
	cond, args, err := everyone.Scope().Where("drafts")
	if err != nil || cond != "1" || len(args) != 0 {
		t.Fatalf("%q %v %v", cond, args, err)
	}
	rows := 0
	if err := db.QueryRow(`SELECT count(*) FROM drafts WHERE ` + cond).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("%d rows, %v", rows, err)
	}
	if _, err := everyone.Grant(2, Edit).Record("drafts", Edit); err != nil {
		t.Error(err)
	}
	if o, err := everyone.CreateFor(" Someone@Example.org ").Owner("drafts"); err != nil || o != "someone@example.org" {
		t.Errorf("CreateFor: %q %v", o, err)
	}
	if _, err := (Everyone{}).Grant(1, Read).Record("drafts", Read); !errors.Is(err, ErrNoGrant) {
		t.Error("the zero Everyone gave a grant")
	}
	_ = p
	Unrestricted("ghosts", "Reads a table nobody declared")
	m, _ := manifest.Parse([]byte(testManifest))
	if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "ghosts") {
		t.Fatalf("New accepted an Unrestricted on an undeclared table: %v", err)
	}
	for _, bad := range []string{"", "two\nlines"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Unrestricted accepted the reason %q", bad)
				}
			}()
			Unrestricted("drafts", bad)
		}()
	}
}

func TestPage(t *testing.T) {
	resetRegistry(t)
	Unrestricted("cases", "The audit page counts cases by month")
	m, err := manifest.Parse([]byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	page := Page(m)
	for _, want := range []string{
		"| Drafts (`drafts`) | Only the person who added the record | Only the person who added the record |",
		"| Cases (`cases`) | The person who added the record, and everyone who holds the Administrator role |",
		"| Ward list (`wardlist`) | Everyone who holds the Ward card role | Everyone who holds the Administrator role |",
		"| Notes | Everyone who uses the app shares the notes |",
		"| Cases | The audit page counts cases by month |",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	resetRegistry(t)
	if !strings.Contains(Page(m), "never reads across everyone's records") {
		t.Error("the page does not say the code never reads across everyone")
	}
}

func TestManifestRecords(t *testing.T) {
	base := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nroles:\n  - name: admin\n    label: Administrator\n  - name: ward\n    label: Ward\n    card: true\nrecords:\n"
	for name, rec := range map[string]string{
		"bad mode":            "  - {table: t, label: T, owner: o, read: secret, change: private}\n",
		"no owner":            "  - {table: t, label: T, read: private, change: private}\n",
		"public no reason":    "  - {table: t, label: T, read: public, change: private, owner: o}\n",
		"undeclared role":     "  - {table: t, label: T, read: role:boss, change: role:boss}\n",
		"managed by user":     "  - {table: t, label: T, owner: o, read: managed:user, change: private}\n",
		"managed by a card":   "  - {table: t, label: T, owner: o, read: managed:ward, change: private}\n",
		"quoted table":        "  - {table: 't\"; DROP', label: T, read: role:admin, change: role:admin}\n",
		"no label":            "  - {table: t, owner: o, read: private, change: private}\n",
		"private with a role": "  - {table: t, label: T, owner: o, read: private:admin, change: private}\n",
		"twice":               "  - {table: t, label: T, owner: o, read: private, change: private}\n  - {table: t, label: T, owner: o, read: private, change: private}\n",
	} {
		if _, err := manifest.Parse([]byte(base + rec)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := manifest.Parse([]byte(base + "  - {table: t, label: T, read: role:ward, change: role:admin}\n")); err != nil {
		t.Errorf("a card-role table: %v", err)
	}
}

func TestNewRefusesUnsafeNames(t *testing.T) {
	_, db := setup(t)
	m := &manifest.Manifest{Records: []manifest.Record{{Table: `drafts" --`, Label: "x", Owner: "author_email", Read: "private", Change: "private"}}}
	if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "plain lower-case") {
		t.Fatalf("New accepted an unsafe table name: %v", err)
	}
}

// Whether a request is a break-glass card's comes from the verified person,
// as the address and roles do, and never from the Card label of an identity
// that app code built with gateway.WithIdentity. A forged label makes no
// card, and a card the router verified is a card whatever the identity says.
func TestTheCardIsTheVerifiedOne(t *testing.T) {
	p, _ := setup(t)
	forgedCard := verified.MarkPerson(gateway.WithIdentity(context.Background(), wardCard), "", "", []string{"ward"})
	if g := identity(forgedCard); g.IsCard() {
		t.Errorf("an identity labelled %q became a card with nothing verified", g.Card)
	}
	if _, err := p.Check(forgedCard, "wardlist", 1, Read); !errors.Is(err, ErrNotFound) {
		t.Errorf("a card label that nothing verified read the ward list: %v", err)
	}
	hiddenCard := verified.MarkPerson(gateway.WithIdentity(context.Background(), gateway.Identity{Roles: []string{"ward"}}), "", "Ward 3", []string{"ward"})
	if g := identity(hiddenCard); g.Card != "Ward 3" {
		t.Errorf("the verified card was lost: %+v", g)
	}
	if _, err := p.Check(hiddenCard, "wardlist", 1, Read); err != nil {
		t.Errorf("a verified card could not read the ward list: %v", err)
	}
	if _, err := p.Check(as(wardCard), "wardlist", 1, Read); err != nil {
		t.Errorf("the ward card through the usual context: %v", err)
	}
}
