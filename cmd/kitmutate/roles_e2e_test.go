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
	if len(res) != 1 || res[0].table != "articles" || !res[0].caught {
		t.Fatalf("%+v, want articles caught", res)
	}
}
