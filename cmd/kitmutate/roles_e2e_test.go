package main

import (
	"bytes"
	"os"
	"testing"
)

// A matrix with a column for each of two privileged roles must catch a
// missing check, as one with Administrator does.
func TestMutationCatchesWithRoleColumns(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/roleexample/app.yaml", pkg: "./testkit/roleexample/", run: "^TestRoleColumns$"}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if got := outcomes(res)["signed identity signature"]; got != unused {
		t.Errorf("the signature run was %s; the role example runs on the headers alone, so it is unused", got)
	}
	if res = tableRuns(res); len(res) != 1 || res[0].table != "articles" || res[0].outcome != caught {
		t.Fatalf("%+v, want articles caught", res)
	}
	// Each operation alone: none may be missed.
	out.Reset()
	res, err = mutate(options{dir: "../..", manifest: "testkit/roleexample/app.yaml", pkg: "./testkit/roleexample/", run: "^TestRoleColumns$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	for name, o := range outcomes(res) {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}
