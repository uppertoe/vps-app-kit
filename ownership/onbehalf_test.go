package ownership

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

const loansManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
records:
  - table: loans
    label: Loans
    owner: borrower_email
    read: managed:admin
    change: role:admin
    create: on_behalf:admin
    recorded_by: lent_by
  - table: drafts
    label: Drafts
    owner: author_email
    read: private
    change: private
`

func loansPolicy(t *testing.T, schema string) (*Policy, error) {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(loansManifest))
	if err != nil {
		t.Fatal(err)
	}
	return New(context.Background(), db, m)
}

const loansSchema = `CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, lent_by TEXT NOT NULL, item TEXT NOT NULL);
CREATE TABLE drafts (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);`

func TestCreateOnBehalf(t *testing.T) {
	p, err := loansPolicy(t, loansSchema)
	if err != nil {
		t.Fatal(err)
	}
	g, err := p.CreateOnBehalf(as(admin), "loans", "  Owner@Example.org ")
	if err != nil {
		t.Fatal(err)
	}
	if o, err := g.Owner("loans"); err != nil || o != "owner@example.org" {
		t.Errorf("owner %q (%v), want the person named, trimmed and in lower case", o, err)
	}
	if by, err := g.RecordedBy("loans"); err != nil || by != "admin@example.org" {
		t.Errorf("recorded by %q (%v), want the administrator", by, err)
	}
	if _, err := g.RecordedBy("drafts"); !errors.Is(err, ErrNoGrant) {
		t.Errorf("the grant served another table: %v", err)
	}
	// Everyone without the role is refused before the address is read, so a
	// refusal says nothing about it.
	for name, ctx := range map[string]context.Context{
		"a member": as(owner), "the network": as(network), "a card": as(card), "an admin card": as(adminCard), "a visitor": context.Background(),
	} {
		for _, named := range []string{"peer@example.org", "not an address"} {
			if _, err := p.CreateOnBehalf(ctx, "loans", named); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s naming %q: %v, want ErrNotFound", name, named, err)
			}
		}
	}
	for _, named := range []string{"", "Peer <peer@example.org>", "peer@example.org, owner@example.org", "peer", "pe er@example.org", "peer@exam\nple.org", strings.Repeat("a", 250) + "@example.org"} {
		if _, err := p.CreateOnBehalf(as(admin), "loans", named); !errors.Is(err, ErrNotAnAddress) {
			t.Errorf("naming %q: %v, want ErrNotAnAddress", named, err)
		}
	}
	// A table without on_behalf takes no one else's name.
	if _, err := p.CreateOnBehalf(as(admin), "drafts", "peer@example.org"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("drafts: %v, want a programming error", err)
	}
	// Create on the same table makes the holder of the role the owner, and
	// records them as the person who added it.
	g, err = p.Create(as(admin), "loans")
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := g.Owner("loans"); o != "admin@example.org" {
		t.Errorf("Create: owner %q", o)
	}
	if by, _ := g.RecordedBy("loans"); by != "admin@example.org" {
		t.Errorf("Create: recorded by %q", by)
	}
	if _, err := p.Create(as(owner), "loans"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a member added a loan: %v", err)
	}
	// A grant from Unrestricted was asked for by nobody in particular.
	if by, err := (Everyone{table: "loans"}).CreateFor("owner@example.org").RecordedBy("loans"); err != nil || by != "" {
		t.Errorf("Unrestricted: %q (%v)", by, err)
	}
}

func TestOnBehalfNeedsItsColumn(t *testing.T) {
	_, err := loansPolicy(t, `CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, item TEXT NOT NULL);
CREATE TABLE drafts (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);`)
	if err == nil || !strings.Contains(err.Error(), "loans.lent_by") {
		t.Fatalf("%v", err)
	}
}

func TestRecordsPageOnBehalf(t *testing.T) {
	m, err := manifest.Parse([]byte(loansManifest))
	if err != nil {
		t.Fatal(err)
	}
	page := Page(m)
	for _, want := range []string{
		"| Everyone who holds the Administrator role, for anyone they name |",
		"Each loan keeps the address of the person who added it in `lent_by`",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
}
