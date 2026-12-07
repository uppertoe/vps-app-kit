// target: internal/c1reviewer/tenancy (package tenancy_test)
//
// Child tables carry their own tenant column. A child whose tenant differs
// from its parent's is unreachable, and CreateUnder never adds under another
// tenant's parent.
package tenancy_test

import (
	"errors"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

func TestChildWhoseTenantDiffersFromItsParentIsUnreachable(t *testing.T) {
	p, _ := setup(t)
	// Comment 3 is beta's under alpha's request 1; comment 4 is alpha's
	// under beta's request 3; comment 5 has no tenant under request 1.
	for _, id := range []int{3, 4, 5} {
		for _, who := range []gateway.Identity{ownerA, adminA, ownerB, adminB, adminNil} {
			for _, a := range []ownership.Action{ownership.Read, ownership.Edit} {
				if _, err := p.Check(as(who), "comments", id, a); err != ownership.ErrNotFound {
					t.Errorf("%+v %v comment %d: %v, want ErrNotFound itself", who, a, id, err)
				}
			}
		}
	}
}

func TestCreateUnderAnotherTenantsParentIsRefused(t *testing.T) {
	p, _ := setup(t)
	if _, err := p.CreateUnder(as(adminA), "comments", 3); err != ownership.ErrNotFound {
		t.Errorf("the alpha administrator added under beta's request: %v, want ErrNotFound itself", err)
	}
	if _, err := p.CreateUnder(as(ownerB), "comments", 1); err != ownership.ErrNotFound {
		t.Errorf("owner@ in beta added under their alpha request: %v, want ErrNotFound itself", err)
	}
	// The same answer as a parent that does not exist.
	if _, err := p.CreateUnder(as(adminA), "comments", 99999); err != ownership.ErrNotFound {
		t.Errorf("a missing parent: %v", err)
	}
}

func TestCreateUnderCarriesTheParentsTenant(t *testing.T) {
	p, db := setup(t)
	g, err := p.CreateUnder(as(adminA), "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := g.Tenant("comments")
	if err != nil || tn != "alpha" {
		t.Fatalf("CreateUnder gave tenant %q, %v", tn, err)
	}
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO comments(request_id, workspace, body) SELECT requests.id, ?, 'new' FROM requests WHERE `+under,
		append([]any{tn}, args...)...)
	if err := ownership.Changed(res, err); err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if got := tenantOf(t, db, "comments", id); !got.Valid || got.String != "alpha" {
		t.Errorf("the new comment's tenant is %+v", got)
	}
}

// Under re-checks the parent inside the INSERT with its tenant: a parent
// that moves to another tenant after CreateUnder gets no child.
func TestUnderRechecksTheParentsTenant(t *testing.T) {
	p, db := setup(t)
	g, err := p.CreateUnder(as(adminA), "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE requests SET workspace = 'beta' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	err = ownership.Changed(db.Exec(`INSERT INTO comments(request_id, workspace, body) SELECT requests.id, 'alpha', 'late' FROM requests WHERE `+under, args...))
	if !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("a comment was added under a request that had moved to beta: %v", err)
	}
}

// A child row reaches the reader only when both its own tenant and its
// parent's match, so a child's Edit grant built before the child moved to
// another tenant changes nothing.
func TestChildWhereRepeatsTheChildsOwnTenant(t *testing.T) {
	p, db := setup(t)
	g, err := p.Check(as(adminA), "comments", 1, ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE comments SET workspace = 'beta' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	cond, args, err := g.Where("comments", ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.Changed(db.Exec(`DELETE FROM comments WHERE `+cond, args...)); !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("a comment that had moved to beta was deleted: %v", err)
	}
}

// Unrestricted's CreateUnderFor on a tenanted child answers ErrNoTenant:
// it has no tenant of its own, and taking the parent's silently would let a
// job add under any tenant's record.
func TestCreateUnderForWithoutATenantIsRefused(t *testing.T) {
	setup(t)
	g := everyComment.CreateUnderFor(1, "")
	if tn, err := g.Tenant("comments"); !errors.Is(err, ownership.ErrNoTenant) {
		t.Errorf("CreateUnderFor on a tenanted child gave tenant %q, %v; want ErrNoTenant", tn, err)
	}
	g = everyBooking.CreateUnderFor(1, "owner@example.org")
	if tn, err := g.Tenant("bookings"); !errors.Is(err, ownership.ErrNoTenant) {
		t.Errorf("CreateUnderFor under the baseline gave tenant %q, %v; want ErrNoTenant", tn, err)
	}
}
