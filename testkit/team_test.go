package testkit

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

func TestOutsiderColumn(t *testing.T) {
	head := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n"
	teamScoped, err := manifest.Parse([]byte(head + "teams: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, team: w, read: private, change: private}\n"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := manifest.Parse([]byte(head + "records:\n  - {table: a, label: A, owner: o, read: private, change: private}\n"))
	if err != nil {
		t.Fatal(err)
	}
	with := func(cell string) *Matrix {
		m, err := ParseMatrix("| Action | Owner | Another person | Administrator | Another team | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|---|\n| Read `a.read` | own | no | yes | " + cell + " | no | no | no |\n")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	without, err := ParseMatrix("| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|\n| Read `a.read` | own | no | yes | no | no | no |\n")
	if err != nil {
		t.Fatal(err)
	}
	// ParseMatrix itself refuses an Another team cell other than no.
	for _, cell := range []string{"yes", "own", "flagged", "own or flagged"} {
		if _, err := ParseMatrix("| Action | Owner | Another person | Administrator | Another team | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|---|\n| Read `a.read` | own | no | yes | " + cell + " | no | no | no |\n"); err == nil || !strings.Contains(err.Error(), "must read no") {
			t.Errorf("an Another team cell of %q: %v", cell, err)
		}
	}
	for name, c := range map[string]struct {
		mf   *manifest.Manifest
		m    *Matrix
		want string
	}{
		"team-scoped with the column":    {teamScoped, with("no"), ""},
		"team-scoped without the column": {teamScoped, without, "needs a column for the administrator in another team"},
		"the column without teams":       {plain, with("no"), "declares no teams"},
		"neither":                        {plain, without, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkOutsiderColumn(c.mf, c.m)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
}
