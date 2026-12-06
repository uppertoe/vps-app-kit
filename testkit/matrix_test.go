package testkit

import (
	"strings"
	"testing"
)

const header = "| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|\n"

func TestParseMatrix(t *testing.T) {
	src := "# Access\n\nSome text.\n\n" + header +
		"| Open a draft `draft.read` | own | own | **own** | no | no | no |\n" +
		"| Read the notes `note.list` | yes | yes | yes | No | yes | yes |\n" +
		"\nA second table, in the ids' own spelling and another order:\n\n" +
		"| What | `card` | `network` | `anonymous` | `admin` | `peer` | `owner` |\n|:--|--|--|--|--|--|--|\n" +
		"| Export `draft.export` | no | no | no | yes | no | no |\n" +
		"\n| Some other table | with | other | columns |\n|---|---|---|---|\n| a | b | c | d |\n"
	m, err := ParseMatrix(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Rows) != 3 {
		t.Fatalf("%d rows", len(m.Rows))
	}
	r := m.Rows[0]
	if r.ID != "draft.read" || r.Cells[Admin] != Own || r.Cells[Card] != No || r.Line != 7 {
		t.Errorf("%+v", r)
	}
	if m.Rows[1].Cells[Anonymous] != No {
		t.Errorf("No was not read as no: %+v", m.Rows[1])
	}
	if e := m.Rows[2]; e.Cells[Admin] != Yes || e.Cells[Owner] != No || e.Cells[Card] != No {
		t.Errorf("reordered columns misread: %+v", e)
	}
}

func TestParseMatrixRefuses(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"no matrix":    {"# Nothing\n", "holds no matrix"},
		"bad cell":     {header + "| Open `a` | maybe | no | no | no | no | no |\n", `reads "maybe"`},
		"no id":        {header + "| Open a draft | no | no | no | no | no | no |\n", "carry its id in backticks"},
		"two ids":      {header + "| `a` or `b` | no | no | no | no | no | no |\n", "carry its id in backticks"},
		"short row":    {header + "| Open `a` | no | no |\n", "the row has 3 cells"},
		"repeated id":  {header + "| Open `a` | no | no | no | no | no | no |\n| Again `a` | no | no | no | no | no | no |\n", "already used on line 3"},
		"missing cell": {header + "| Open `a` | no | no | no | no | no |  |\n", `cell of ` + "`a`" + ` reads ""`},
	} {
		_, err := ParseMatrix(c.src)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A header naming one identity twice is not a matrix header at all.
	if _, err := ParseMatrix("| A | Owner | Owner | Administrator | Not signed in | Network | Card |\n|---|---|---|---|---|---|---|\n| x `a` | no | no | no | no | no | no |\n"); err == nil {
		t.Error("a header with a repeated identity was read as a matrix")
	}
}

func TestIdentities(t *testing.T) {
	ids := Identities(nil, "", "")
	if ids[Admin].Roles[1] != "admin" || ids[Owner].Email == ids[Peer].Email || ids[Network].Named() || ids[Card].Named() {
		t.Fatalf("%+v", ids)
	}
	if g := ids[Card].Gateway(); !g.IsCard() || g.Named() {
		t.Errorf("the card names someone: %+v", g)
	}
}
