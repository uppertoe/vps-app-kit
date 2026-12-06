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
	if len(res) != 1 || res[0].table != "recipes" || !res[0].caught {
		t.Fatalf("%+v, want recipes caught", res)
	}
}
