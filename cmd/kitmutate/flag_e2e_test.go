package main

import (
	"bytes"
	"os"
	"testing"
)

// A table with a read flag has its checks switched off like any other, and
// the matrix's flagged and unflagged records must catch it.
func TestMutationCatchesAFlaggedTable(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/flagexample/app.yaml", pkg: "./testkit/flagexample/", run: "^TestFlaggedApp$"}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if res = tableRuns(res); len(res) != 1 || res[0].table != "recipes" || res[0].outcome != caught {
		t.Fatalf("%+v, want recipes caught", res)
	}
	// Each operation alone: a flagged record that a reader may see anyway
	// must never count as let through, so read and list are caught on the
	// unflagged records, and nothing is missed.
	out.Reset()
	res, err = mutate(options{dir: "../..", manifest: "testkit/flagexample/app.yaml", pkg: "./testkit/flagexample/", run: "^TestFlaggedApp$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	for _, name := range []string{"recipes read", "recipes list"} {
		if got[name] != caught {
			t.Errorf("%s was %s, want caught", name, got[name])
		}
	}
	for name, o := range got {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}
