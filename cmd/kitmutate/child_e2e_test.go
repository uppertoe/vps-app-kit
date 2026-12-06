package main

import (
	"bytes"
	"os"
	"testing"
)

// A child table's link to its parent is switched off on its own, and the
// matrix's children under foreign parents must catch it.
func TestMutationCatchesAChildTable(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/childexample/app.yaml", pkg: "./testkit/childexample/", run: "^TestChildApp$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	for _, name := range []string{"comments", "comments parent", "notes", "notes create", "requests", "requests edit"} {
		if got[name] != caught {
			t.Errorf("%s was %s, want caught", name, got[name])
		}
	}
	// Only administrators reach the notes, and they may change every
	// request, so the notes' link to their request never decides anything:
	// switching it off lets nobody further.
	if got["notes parent"] != guarded {
		t.Errorf("notes parent was %s, want guarded", got["notes parent"])
	}
	for _, name := range []string{"comments read", "comments list", "comments edit", "comments create"} {
		if _, ok := got[name]; ok {
			t.Errorf("%s ran, but comments leaves every mode to its parent", name)
		}
	}
	for name, o := range got {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}
