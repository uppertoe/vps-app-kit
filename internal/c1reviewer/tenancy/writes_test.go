// target: internal/c1reviewer/tenancy (package tenancy_test)
//
// Changes, deletes and creates across tenants.
package tenancy_test

import (
	"errors"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

func TestEditAndDeleteAcrossTenantsAreRefused(t *testing.T) {
	p, db := setup(t)
	for _, c := range []struct {
		table string
		id    int
	}{{"requests", 3}, {"notices", 2}, {"resources", 3}, {"loans", 2}, {"comments", 2}} {
		if _, err := p.Check(as(adminA), c.table, c.id, ownership.Edit); !errors.Is(err, ownership.ErrNotFound) {
			t.Errorf("the alpha administrator may change beta's %s %d: %v", c.table, c.id, err)
		}
	}
	before, _ := body(t, db, "requests", 3)
	if before != "req-b-owner" {
		t.Fatalf("fixture changed: %q", before)
	}
}

// Where repeats the tenant condition in the statement that changes the row,
// so a row that moves to another tenant between Check and the write is left
// alone, for an UPDATE and for a DELETE.
func TestWhereRepeatsTheTenantInTheWrite(t *testing.T) {
	for _, stmt := range []string{
		`UPDATE requests SET body = 'changed' WHERE `,
		`DELETE FROM requests WHERE `,
	} {
		p, db := setup(t)
		g, err := p.Check(as(adminA), "requests", 1, ownership.Edit)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE requests SET workspace = 'beta' WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		cond, args, err := g.Where("requests", ownership.Edit)
		if err != nil {
			t.Fatal(err)
		}
		if err := ownership.Changed(db.Exec(stmt+cond, args...)); !errors.Is(err, ownership.ErrNotFound) {
			t.Errorf("%q changed a row that had moved to beta: %v", stmt, err)
		}
		if b, ok := body(t, db, "requests", 1); !ok || b != "req-a-owner" {
			t.Errorf("%q: the row moved to beta now reads %q (present %v)", stmt, b, ok)
		}
	}
}

// The same with an alias, through WhereAs.
func TestWhereAsRepeatsTheTenant(t *testing.T) {
	p, db := setup(t)
	g, err := p.Check(as(adminA), "notices", 1, ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE notices SET workspace = 'beta' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	cond, args, err := g.WhereAs("notices", ownership.Edit, "n")
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.Changed(db.Exec(`UPDATE notices AS n SET body = 'changed' WHERE `+cond, args...)); !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("WhereAs changed a notice that had moved to beta: %v", err)
	}
}

// A grant to read is not a grant to change, and a read grant's Where must
// not be usable to change a row of another tenant either.
func TestReadGrantCannotBeUsedToWrite(t *testing.T) {
	p, _ := setup(t)
	g, err := p.Check(as(ownerA), "resources", 1, ownership.Read)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Where("resources", ownership.Edit); !errors.Is(err, ownership.ErrNoGrant) {
		t.Errorf("a read grant on the baseline gave an edit condition: %v", err)
	}
}

// Create carries the reader's tenant, and nothing else decides it.
func TestCreateCarriesTheReadersTenant(t *testing.T) {
	p, _ := setup(t)
	for _, c := range []struct {
		who   gateway.Identity
		table string
		want  string
	}{
		{ownerA, "requests", "alpha"},
		{ownerB, "requests", "beta"},
		{adminA, "resources", "alpha"},
		{adminB, "resources", "beta"},
		{ownerA, "recipes", "alpha"},
		{networkA, "notices", "alpha"},
	} {
		g, err := p.Create(as(c.who), c.table)
		if err != nil {
			t.Errorf("%+v Create %s: %v", c.who, c.table, err)
			continue
		}
		got, err := g.Tenant(c.table)
		if err != nil || got != c.want {
			t.Errorf("%+v Create %s: tenant %q %v, want %q", c.who, c.table, got, err, c.want)
		}
		if _, err := g.Tenant("notices_other"); err == nil {
			t.Errorf("Tenant answered for a table the grant is not for")
		}
	}
}

// Adding a record needs a tenant. A reader the gateway names no tenant for,
// a visitor on a create: public table included, gets no grant, so a store
// cannot add a row with a NULL or empty tenant, which on a baseline table
// every tenant would read.
func TestCreateWithoutATenantIsRefused(t *testing.T) {
	p, _ := setup(t)
	for _, c := range []struct {
		name  string
		r     reader
		table string
	}{
		{"administrator with no tenant on requests", reader{ctx: as(adminNil)}, "requests"},
		{"administrator with no tenant on the baseline", reader{ctx: as(adminNil)}, "resources"},
		{"card with no tenant on a create: public table", reader{ctx: as(cardNil)}, "notices"},
		{"visitor on a create: public table", reader{ctx: noIdentity()}, "notices"},
	} {
		g, err := p.Create(c.r.ctx, c.table)
		if err == nil {
			tn, terr := g.Tenant(c.table)
			t.Errorf("%s: Create gave a grant (tenant %q, %v)", c.name, tn, terr)
			continue
		}
		if !errors.Is(err, ownership.ErrNoTenant) && !errors.Is(err, ownership.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNoTenant or ErrNotFound", c.name, err)
		}
		if _, err := g.Owner(c.table); err == nil {
			t.Errorf("%s: the refused grant still gives an owner", c.name)
		}
		if _, err := g.Tenant(c.table); err == nil {
			t.Errorf("%s: the refused grant still gives a tenant", c.name)
		}
	}
}

// The zero grant, and grants from Check, give no tenant to store.
func TestOnlyCreateGrantsGiveATenant(t *testing.T) {
	p, _ := setup(t)
	if _, err := (ownership.Grant{}).Tenant("requests"); err == nil {
		t.Error("the zero grant gave a tenant")
	}
	g, err := p.Check(as(adminA), "requests", 1, ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if tn, err := g.Tenant("requests"); err == nil && tn != "alpha" {
		t.Errorf("an edit grant gave the tenant %q", tn)
	}
}
