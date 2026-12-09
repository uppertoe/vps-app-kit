// target: internal/c1reviewer/teams (package teams_test)
//
// Changes, deletes and creates across teams.
package teams_test

import (
	"errors"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

func TestEditAndDeleteAcrossTeamsAreRefused(t *testing.T) {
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

// Where repeats the team condition in the statement that changes the row,
// so a row that moves to another team between Check and the write is left
// alone, for an UPDATE and for a DELETE.
func TestWhereRepeatsTheTeamInTheWrite(t *testing.T) {
	for _, stmt := range []string{
		`UPDATE requests SET body = 'changed' WHERE `,
		`DELETE FROM requests WHERE `,
	} {
		p, db := setup(t)
		g, err := p.Check(as(adminA), "requests", 1, ownership.Edit)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE requests SET team = 'beta' WHERE id = 1`); err != nil {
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
func TestWhereAsRepeatsTheTeam(t *testing.T) {
	p, db := setup(t)
	g, err := p.Check(as(adminA), "notices", 1, ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE notices SET team = 'beta' WHERE id = 1`); err != nil {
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
// not be usable to change a row of another team either.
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

// Create carries the reader's team, and nothing else decides it.
func TestCreateCarriesTheReadersTeam(t *testing.T) {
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
		got, err := g.Team(c.table)
		if err != nil || got != c.want {
			t.Errorf("%+v Create %s: team %q %v, want %q", c.who, c.table, got, err, c.want)
		}
		if _, err := g.Team("notices_other"); err == nil {
			t.Errorf("Team answered for a table the grant is not for")
		}
	}
}

// Adding a record needs a team. A reader the gateway names no team for,
// a visitor on a create: public table included, gets no grant, so a store
// cannot add a row with a NULL or empty team, which on a baseline table
// every team would read.
func TestCreateWithoutATeamIsRefused(t *testing.T) {
	p, _ := setup(t)
	for _, c := range []struct {
		name  string
		r     reader
		table string
	}{
		{"administrator with no team on requests", reader{ctx: as(adminNil)}, "requests"},
		{"administrator with no team on the baseline", reader{ctx: as(adminNil)}, "resources"},
		{"card with no team on a create: public table", reader{ctx: as(cardNil)}, "notices"},
		{"visitor on a create: public table", reader{ctx: noIdentity()}, "notices"},
	} {
		g, err := p.Create(c.r.ctx, c.table)
		if err == nil {
			tn, terr := g.Team(c.table)
			t.Errorf("%s: Create gave a grant (team %q, %v)", c.name, tn, terr)
			continue
		}
		if !errors.Is(err, ownership.ErrNoTeam) && !errors.Is(err, ownership.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNoTeam or ErrNotFound", c.name, err)
		}
		if _, err := g.Owner(c.table); err == nil {
			t.Errorf("%s: the refused grant still gives an owner", c.name)
		}
		if _, err := g.Team(c.table); err == nil {
			t.Errorf("%s: the refused grant still gives a team", c.name)
		}
	}
}

// The zero grant, and grants from Check, give no team to store.
func TestOnlyCreateGrantsGiveATeam(t *testing.T) {
	p, _ := setup(t)
	if _, err := (ownership.Grant{}).Team("requests"); err == nil {
		t.Error("the zero grant gave a team")
	}
	g, err := p.Check(as(adminA), "requests", 1, ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if tn, err := g.Team("requests"); err == nil && tn != "alpha" {
		t.Errorf("an edit grant gave the team %q", tn)
	}
}
