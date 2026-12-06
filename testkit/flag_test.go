package testkit

import "testing"

func TestParseFlaggedCells(t *testing.T) {
	m, err := ParseMatrix(header + "| See the recipes `recipe.list` | own or flagged | Own+Flagged | **own,  flagged** | no | flagged | Flagged |\n")
	if err != nil {
		t.Fatal(err)
	}
	c := m.Rows[0].Cells
	if c[Owner] != OwnOrFlagged || c[Peer] != OwnOrFlagged || c[Admin] != OwnOrFlagged || c[Network] != Flagged || c[Card] != Flagged {
		t.Errorf("%+v", c)
	}
}

func TestPermits(t *testing.T) {
	for _, c := range []struct {
		cell    Cell
		owner   string
		flagged bool
		want    bool
	}{
		{Own, Owner, false, true}, {Own, Peer, true, false},
		{Flagged, Owner, false, false}, {Flagged, Peer, true, true},
		{OwnOrFlagged, Owner, false, true}, {OwnOrFlagged, Peer, false, false}, {OwnOrFlagged, Peer, true, true},
		{Yes, Peer, false, true}, {No, Owner, true, false},
	} {
		if got := permits(c.cell, Owner, c.owner, c.flagged); got != c.want {
			t.Errorf("%s on %s's record (flagged %v): %v", c.cell, c.owner, c.flagged, got)
		}
	}
}
