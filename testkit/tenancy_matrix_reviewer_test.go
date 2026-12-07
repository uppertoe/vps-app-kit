// target: testkit (package testkit_test)
//
// Reviewer tests for C1: the access matrix's Another tenant column. The
// design note says every cell must read "no" but not whether ParseMatrix or
// Run enforces it. These tests accept either: a matrix with a "yes" there
// must be refused by ParseMatrix, or the parsed cell must read no (so Run
// can be relied on to refuse it; see FINDINGS.md).
package testkit_test

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/testkit"
)

const rvTenantMatrix = `# Access matrix

| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card | Another tenant |
|---|---|---|---|---|---|---|---|
| See their drafts ` + "`draft.list`" + ` | own | own | own | no | no | no | %s |
`

func rvMatrix(cell string) string { return strings.Replace(rvTenantMatrix, "%s", cell, 1) }

// rvSix are the six readers' keys on main; the seventh column is whichever
// key is not among them.
var rvSix = map[string]bool{testkit.Owner: true, testkit.Peer: true, testkit.Admin: true, testkit.Anonymous: true, testkit.Network: true, testkit.Card: true}

func rvTenantCells(m *testkit.Matrix) []testkit.Cell {
	var out []testkit.Cell
	for _, r := range m.Rows {
		for col, c := range r.Cells {
			if !rvSix[col] {
				out = append(out, c)
			}
		}
	}
	return out
}

func TestAnotherTenantColumnParsesWithNo(t *testing.T) {
	m, err := testkit.ParseMatrix(rvMatrix("no"))
	if err != nil {
		t.Fatalf("a matrix with an Another tenant column of no: %v", err)
	}
	cells := rvTenantCells(m)
	for _, c := range cells {
		if c != testkit.No {
			t.Errorf("cell %q", c)
		}
	}
	if len(cells) == 0 {
		t.Error("the Another tenant column was dropped by the parser, so Run cannot check it")
	}
}

func TestAnotherTenantCellOtherThanNoIsRefused(t *testing.T) {
	for _, cell := range []string{"yes", "own", "flagged", "own or flagged", "No", "NO", " no*", ""} {
		m, err := testkit.ParseMatrix(rvMatrix(cell))
		if err != nil {
			continue
		}
		for _, c := range rvTenantCells(m) {
			if c != testkit.No {
				t.Errorf("ParseMatrix accepted %q in the Another tenant column; Run must refuse it, and the design does not say it does", cell)
			}
		}
	}
}
