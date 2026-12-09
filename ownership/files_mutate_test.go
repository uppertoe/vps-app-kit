//go:build ownership_mutate

package ownership

import (
	"errors"
	"testing"
)

// The team arm of the mutation build, for an app whose teams keep their
// records in files, hands the lookup the first team's file whoever asks, so a
// check that is correct only because each team has a file of its own fails.
func TestMutationTeamArmOpensTheWrongFile(t *testing.T) {
	p, st, _ := filesSetup(t, "ws-a", "ws-b")
	addRequest(t, st, ownerA, "r1", "a1")
	if _, err := p.Check(as(adminB), "requests", "r1", Read); !errors.Is(err, ErrNotFound) {
		t.Fatalf("before the mutation: %v", err)
	}
	t.Setenv("KIT_OWNERSHIP_DISABLE", "requests:team")
	if _, err := p.Check(as(adminB), "requests", "r1", Read); err != nil {
		t.Errorf("with the team arm switched off, the other team's admin was still refused: %v", err)
	}
	t.Setenv("KIT_OWNERSHIP_DISABLE", "comments:team")
	if _, err := p.Check(as(adminB), "requests", "r1", Read); !errors.Is(err, ErrNotFound) {
		t.Errorf("another table's arm switched off changed requests: %v", err)
	}
}
