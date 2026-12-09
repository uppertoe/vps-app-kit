package main

import (
	"bytes"
	"os"
	"testing"
)

// A matrix with a column for the administrator in another team must catch
// a missing team condition, as well as a missing check on a table.
func TestMutationCatchesAMissingTeamCondition(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/teamexample/app.yaml", pkg: "./testkit/teamexample/", run: "^TestTeamMatrix$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	for _, table := range []string{"requests", "resources", "notes"} {
		if got[table+" team"] != caught {
			t.Errorf("the team condition on %s switched off was %v, want caught", table, got[table+" team"])
		}
	}
	for name, o := range got {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}
