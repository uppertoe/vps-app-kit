// target: internal/c1reviewer/tenancy (package tenancy_test)
//
// Records added for someone else (on_behalf), and records added outside a
// request (CreateFor, CreateForTenant).
package tenancy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// The record lands in the actor's tenant whatever address is named: an
// address of a member of another workspace, the same address in both, or
// an address shaped like a tenant.
func TestOnBehalfStoresTheActorsTenant(t *testing.T) {
	p, _ := setup(t)
	for _, named := range []string{"owner@example.org", "boss@example.org", "beta@example.org", "someone@beta.example.org", "nobody@example.org"} {
		g, err := p.CreateOnBehalf(as(adminA), "loans", named)
		if err != nil {
			t.Errorf("the alpha administrator recording a loan for %s: %v", named, err)
			continue
		}
		if tn, err := g.Tenant("loans"); err != nil || tn != "alpha" {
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
	if tn, _ := g.Tenant("loans"); tn != "beta" {
		t.Errorf("the beta administrator's loan is stored in %q", tn)
	}
}

// A person who does not hold the role, and a role holder the gateway names
// no tenant for, are refused before the address is read: the answer is the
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
func TestOnBehalfLoanIsInvisibleToTheNamedPersonsOtherTenant(t *testing.T) {
	p, db := setup(t)
	g, err := p.CreateOnBehalf(as(adminB), "loans", "peer@example.org")
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := g.Owner("loans")
	tn, _ := g.Tenant("loans")
	by, _ := g.RecordedBy("loans")
	res, err := db.Exec(`INSERT INTO loans(borrower_email, lent_by, workspace, body) VALUES (?, ?, ?, 'loan-new')`, owner, by, tn)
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

func TestCreateForOnATenantedTableIsRefused(t *testing.T) {
	setup(t)
	g, err := createFor(everyRequest, "requests", "owner@example.org")
	if !errors.Is(err, ownership.ErrNoTenant) {
		t.Errorf("CreateFor on a tenanted table: %v, want ErrNoTenant", err)
	}
	if _, err := g.Owner("requests"); err == nil {
		t.Error("CreateFor's refused grant still gives an owner, so a store could insert with a NULL tenant")
	}
}

func TestCreateForTenantTakesOnlyAValidTenant(t *testing.T) {
	setup(t)
	g, err := createForTenant(everyRequest, "requests", "owner@example.org", "alpha")
	if err != nil {
		t.Fatalf("a valid tenant: %v", err)
	}
	if tn, _ := g.Tenant("requests"); tn != "alpha" {
		t.Errorf("stored tenant %q", tn)
	}
	for _, bad := range badTenants() {
		g, err := createForTenant(everyRequest, "requests", "owner@example.org", bad)
		if !errors.Is(err, ownership.ErrNoTenant) {
			tn, _ := g.Tenant("requests")
			t.Errorf("CreateForTenant(%q): tenant %q, %v; want ErrNoTenant", bad, tn, err)
		}
		if _, err := g.Owner("requests"); err == nil {
			t.Errorf("CreateForTenant(%q): the refused grant still gives an owner", bad)
		}
	}
}

// The tenant must not be normalised into a valid one: " alpha", "ALPHA"
// and "alpha\n" are refused, not trimmed or lower-cased into alpha.
func TestCreateForTenantNeverNormalises(t *testing.T) {
	setup(t)
	for _, bad := range []string{" alpha", "alpha ", "ALPHA", "Alpha", "alpha\n", "\talpha"} {
		g, err := createForTenant(everyRequest, "requests", "owner@example.org", bad)
		if err == nil {
			tn, _ := g.Tenant("requests")
			t.Errorf("CreateForTenant(%q) was accepted as %q", bad, tn)
		}
	}
}

// badTenants are values the claim regex ^[a-z][a-z0-9_-]{0,63}$ refuses.
func badTenants() []string {
	return []string{
		"", " ", "A", "Alpha", "ALPHA", "1abc", "100", "0100", "1e2", "-a", "_a",
		strings.Repeat("a", 65), "a:b", "a/b", "a.b", "a b", "a|b", "a\x00b", "alpha\x00",
		"a\nb", "аlpha" /* Cyrillic а */, "ａlpha" /* fullwidth */, "alpha\u200b", "alphá",
		"ǆ", "ß", "%", "*",
	}
}
