// target: internal/c1reviewer/teams (package teams_test)
//
// Records added for someone else (on_behalf), and records added outside a
// request (CreateFor, CreateForTeam).
package teams_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// The record lands in the actor's team whatever address is named: an
// address of a member of another team, the same address in both, or
// an address shaped like a team.
func TestOnBehalfStoresTheActorsTeam(t *testing.T) {
	p, _ := setup(t)
	for _, named := range []string{"owner@example.org", "boss@example.org", "beta@example.org", "someone@beta.example.org", "nobody@example.org"} {
		g, err := p.CreateOnBehalf(as(adminA), "loans", named)
		if err != nil {
			t.Errorf("the alpha administrator recording a loan for %s: %v", named, err)
			continue
		}
		if tn, err := g.Team("loans"); err != nil || tn != "alpha" {
			t.Errorf("a loan for %s is stored in %q (%v), want alpha", named, tn, err)
		}
		if by, _ := g.RecordedBy("loans"); by != "admin@example.org" {
			t.Errorf("recorded by %q", by)
		}
	}
	g, err := p.CreateOnBehalf(as(adminB), "loans", "owner@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if tn, _ := g.Team("loans"); tn != "beta" {
		t.Errorf("the beta administrator's loan is stored in %q", tn)
	}
}

// A person who does not hold the role, and a role holder the gateway names
// no team for, are refused before the address is read: the answer is the
// same for a well-formed address and for one that is not an address.
func TestOnBehalfRefusalComesBeforeTheAddressIsRead(t *testing.T) {
	p, _ := setup(t)
	for _, who := range []gateway.Identity{ownerA, ownerB, adminNil, networkA, cardNil} {
		_, good := p.CreateOnBehalf(as(who), "loans", "owner@example.org")
		_, bad := p.CreateOnBehalf(as(who), "loans", "not an address\x00")
		if good == nil {
			t.Errorf("%+v may record a loan for someone", who)
			continue
		}
		if errors.Is(bad, ownership.ErrNotAnAddress) || good.Error() != bad.Error() {
			t.Errorf("%+v: the refusal depends on the address (%v / %v)", who, good, bad)
		}
	}
}

// An administrator in beta naming an alpha member does not reach alpha:
// the loan is beta's, and alpha's administrator cannot see it.
func TestOnBehalfLoanIsInvisibleToTheNamedPersonsOtherTeam(t *testing.T) {
	p, db := setup(t)
	g, err := p.CreateOnBehalf(as(adminB), "loans", "peer@example.org")
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := g.Owner("loans")
	tn, _ := g.Team("loans")
	by, _ := g.RecordedBy("loans")
	res, err := db.Exec(`INSERT INTO loans(borrower_email, lent_by, team, body) VALUES (?, ?, ?, 'loan-new')`, owner, by, tn)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := p.Check(as(peerA), "loans", id, ownership.Read); !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("peer@ in alpha reads a loan beta recorded in their name: %v", err)
	}
	if _, err := p.Check(as(adminA), "loans", id, ownership.Read); !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("alpha's administrator reads beta's loan: %v", err)
	}
}

func TestCreateForOnATeamScopedTableIsRefused(t *testing.T) {
	setup(t)
	g, err := createFor(everyRequest, "requests", "owner@example.org")
	if !errors.Is(err, ownership.ErrNoTeam) {
		t.Errorf("CreateFor on a team-scoped table: %v, want ErrNoTeam", err)
	}
	if _, err := g.Owner("requests"); err == nil {
		t.Error("CreateFor's refused grant still gives an owner, so a store could insert with a NULL team")
	}
}

func TestCreateForTeamTakesOnlyAValidTeam(t *testing.T) {
	setup(t)
	g, err := createForTeam(everyRequest, "requests", "owner@example.org", "alpha")
	if err != nil {
		t.Fatalf("a valid team: %v", err)
	}
	if tn, _ := g.Team("requests"); tn != "alpha" {
		t.Errorf("stored team %q", tn)
	}
	for _, bad := range badTeams() {
		g, err := createForTeam(everyRequest, "requests", "owner@example.org", bad)
		if !errors.Is(err, ownership.ErrNoTeam) {
			tn, _ := g.Team("requests")
			t.Errorf("CreateForTeam(%q): team %q, %v; want ErrNoTeam", bad, tn, err)
		}
		if _, err := g.Owner("requests"); err == nil {
			t.Errorf("CreateForTeam(%q): the refused grant still gives an owner", bad)
		}
	}
}

// The team must not be normalised into a valid one: " alpha", "ALPHA"
// and "alpha\n" are refused, not trimmed or lower-cased into alpha.
func TestCreateForTeamNeverNormalises(t *testing.T) {
	setup(t)
	for _, bad := range []string{" alpha", "alpha ", "ALPHA", "Alpha", "alpha\n", "\talpha"} {
		g, err := createForTeam(everyRequest, "requests", "owner@example.org", bad)
		if err == nil {
			tn, _ := g.Team("requests")
			t.Errorf("CreateForTeam(%q) was accepted as %q", bad, tn)
		}
	}
}

// badTeams are values the claim regex ^[a-z][a-z0-9_-]{0,63}$ refuses.
func badTeams() []string {
	return []string{
		"", " ", "A", "Alpha", "ALPHA", "1abc", "100", "0100", "1e2", "-a", "_a",
		strings.Repeat("a", 65), "a:b", "a/b", "a.b", "a b", "a|b", "a\x00b", "alpha\x00",
		"a\nb", "аlpha" /* Cyrillic а */, "ａlpha" /* fullwidth */, "alpha\u200b", "alphá",
		"ǆ", "ß", "%", "*",
	}
}
