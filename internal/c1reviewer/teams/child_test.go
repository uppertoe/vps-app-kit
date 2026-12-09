// target: internal/c1reviewer/teams (package teams_test)
//
// Child tables carry their own team column. A child whose team differs
// from its parent's is unreachable, and CreateUnder never adds under another
// team's parent.
package teams_test

import (
	"errors"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

func TestChildWhoseTeamDiffersFromItsParentIsUnreachable(t *testing.T) {
	p, _ := setup(t)
	// Comment 3 is beta's under alpha's request 1; comment 4 is alpha's
	// under beta's request 3; comment 5 has no team under request 1.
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

func TestCreateUnderAnotherTeamsParentIsRefused(t *testing.T) {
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

func TestCreateUnderCarriesTheParentsTeam(t *testing.T) {
	p, db := setup(t)
	g, err := p.CreateUnder(as(adminA), "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := g.Team("comments")
	if err != nil || tn != "alpha" {
		t.Fatalf("CreateUnder gave team %q, %v", tn, err)
	}
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec(`INSERT INTO comments(request_id, team, body) SELECT requests.id, ?, 'new' FROM requests WHERE `+under,
		append([]any{tn}, args...)...)
	if err := ownership.Changed(res, err); err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if got := teamOf(t, db, "comments", id); !got.Valid || got.String != "alpha" {
		t.Errorf("the new comment's team is %+v", got)
	}
}

// Under re-checks the parent inside the INSERT with its team: a parent
// that moves to another team after CreateUnder gets no child.
func TestUnderRechecksTheParentsTeam(t *testing.T) {
	p, db := setup(t)
	g, err := p.CreateUnder(as(adminA), "comments", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE requests SET team = 'beta' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	under, args, err := g.Under("comments")
	if err != nil {
		t.Fatal(err)
	}
	err = ownership.Changed(db.Exec(`INSERT INTO comments(request_id, team, body) SELECT requests.id, 'alpha', 'late' FROM requests WHERE `+under, args...))
	if !errors.Is(err, ownership.ErrNotFound) {
		t.Errorf("a comment was added under a request that had moved to beta: %v", err)
	}
}

// A child row reaches the reader only when both its own team and its
// parent's match, so a child's Edit grant built before the child moved to
// another team changes nothing.
func TestChildWhereRepeatsTheChildsOwnTeam(t *testing.T) {
	p, db := setup(t)
	g, err := p.Check(as(adminA), "comments", 1, ownership.Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE comments SET team = 'beta' WHERE id = 1`); err != nil {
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

// Unrestricted's CreateUnderFor on a team-scoped child answers ErrNoTeam:
// it has no team of its own, and taking the parent's silently would let a
// job add under any team's record.
func TestCreateUnderForWithoutATeamIsRefused(t *testing.T) {
	setup(t)
	g := everyComment.CreateUnderFor(1, "")
	if tn, err := g.Team("comments"); !errors.Is(err, ownership.ErrNoTeam) {
		t.Errorf("CreateUnderFor on a team-scoped child gave team %q, %v; want ErrNoTeam", tn, err)
	}
	g = everyBooking.CreateUnderFor(1, "owner@example.org")
	if tn, err := g.Team("bookings"); !errors.Is(err, ownership.ErrNoTeam) {
		t.Errorf("CreateUnderFor under the baseline gave team %q, %v; want ErrNoTeam", tn, err)
	}
}
