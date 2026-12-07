// target: internal/c1reviewer/tenancy (package tenancy_test)
//
// The baseline: rows with a NULL tenant on a table that declares
// baseline: true. Every tenant reads them; nobody changes, deletes or adds
// them through a grant or a scope.
package tenancy_test

import (
	"errors"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// Package-level, as kitlint requires, so that the reasons are published.
var (
	everyResource = ownership.Unrestricted("resources", "Reviewer test: the baseline is not changed through Unrestricted either")
	everyBooking  = ownership.Unrestricted("bookings", "Reviewer test: a job adds a booking under a resource")
	everyComment  = ownership.Unrestricted("comments", "Reviewer test: a job adds a comment under a request")
	everyRequest  = ownership.Unrestricted("requests", "Reviewer test: a job adds a request for a named person")
)

func TestEveryTenantReadsTheBaseline(t *testing.T) {
	p, _ := setup(t)
	for _, who := range []gateway.Identity{ownerA, adminA, ownerB, adminB, adminNil, networkA} {
		if _, err := p.Check(as(who), "resources", 1, ownership.Read); err != nil {
			t.Errorf("%+v could not read the baseline: %v", who, err)
		}
	}
}

func TestNobodyChangesTheBaselineThroughAGrant(t *testing.T) {
	p, db := setup(t)
	for _, who := range []gateway.Identity{adminA, adminB, adminNil, ownerA, networkA, cardNil} {
		if _, err := p.Check(as(who), "resources", 1, ownership.Edit); err != ownership.ErrNotFound {
			t.Errorf("%+v may change the baseline row: %v, want ErrNotFound itself", who, err)
		}
	}
	if b, _ := body(t, db, "resources", 1); b != "res-baseline" {
		t.Errorf("the baseline row now reads %q", b)
	}
}

// An administrator's own edit grant, built while the row was theirs, must
// not change it once it has become a baseline row (tenant set to NULL).
func TestEditGrantDoesNotReachARowThatBecameBaseline(t *testing.T) {
	p, db := setup(t)
	g, err := p.Check(as(adminA), "resources", 2, ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE resources SET workspace = NULL WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	cond, args, err := g.Where("resources", ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.Changed(db.Exec(`DELETE FROM resources WHERE `+cond, args...)); !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("an edit grant deleted a row that had become baseline: %v", err)
	}
}

// The design says nobody changes a baseline row through any grant. That
// includes a grant from Unrestricted, which otherwise crosses tenants on
// purpose. If the owner decides Unrestricted may change the baseline, this
// test should be removed and the decision published.
func TestUnrestrictedEditGrantDoesNotChangeTheBaseline(t *testing.T) {
	_, db := setup(t)
	g := everyResource.Grant(1, ownership.Edit)
	cond, args, err := g.Where("resources", ownership.Edit)
	if err != nil {
		return // refusing to build the condition is also safe
	}
	if err := ownership.Changed(db.Exec(`UPDATE resources SET body = 'changed' WHERE `+cond, args...)); err == nil {
		t.Error("an Unrestricted edit grant changed the baseline row")
	}
}

// A list scope admits the baseline, so it is for reading only. testkit is
// what fails a request that changes a baseline row (see FINDINGS.md); here
// we record the fact the safeguard depends on: the scope admits the row,
// so a store that wrote through a scope would change it.
func TestScopeAdmitsTheBaselineSoMustNeverBeWrittenThrough(t *testing.T) {
	p, db := setup(t)
	sc, err := p.Visible(as(adminA), "resources")
	if err != nil {
		t.Fatal(err)
	}
	got := bodies(t, db, "resources", sc)
	if set(got...) != set("res-baseline", "res-a") {
		t.Fatalf("scope admits [%s]", set(got...))
	}
}

// Creating on a baseline table never makes a baseline row: Create stores
// the reader's tenant, CreateFor without a tenant is refused, and
// CreateForTenant needs a valid one.
func TestNothingCreatesABaselineRow(t *testing.T) {
	p, _ := setup(t)
	g, err := p.Create(as(adminA), "resources")
	if err != nil {
		t.Fatal(err)
	}
	if tn, err := g.Tenant("resources"); err != nil || tn == "" {
		t.Errorf("Create on the baseline table gave tenant %q, %v", tn, err)
	}
	if _, err := createFor(everyResource, "resources", "admin@example.org"); !errors.Is(err, ownership.ErrNoTenant) {
		t.Errorf("CreateFor on the baseline table: %v, want ErrNoTenant", err)
	}
	if _, err := createForTenant(everyResource, "resources", "admin@example.org", ""); !errors.Is(err, ownership.ErrNoTenant) {
		t.Errorf("CreateForTenant with an empty tenant on the baseline table: %v, want ErrNoTenant", err)
	}
}

// A child under a baseline parent: CreateUnder needs the right to change
// the parent, which nobody holds on a baseline row, so nobody adds a child
// under it through a grant. (Bookings on shared resources therefore need
// another route; see FINDINGS.md.)
func TestCreateUnderABaselineParentIsRefused(t *testing.T) {
	p, _ := setup(t)
	for _, who := range []gateway.Identity{ownerA, adminA, adminB, adminNil} {
		if _, err := p.CreateUnder(as(who), "bookings", 1); !errors.Is(err, ownership.ErrNotFound) && !errors.Is(err, ownership.ErrNoTenant) {
			t.Errorf("%+v added under the baseline resource: %v", who, err)
		}
	}
}
