package main

import (
	"bytes"
	"os"
	"testing"
)

// A child list read through ownership.VisibleUnder, under the request its
// grant names, is guarded by the request's own check, which the matrix
// catches; the same list built from Visible with the app's own
// "AND request_id = ?" cannot be proved confined, and stays MISSED.
func TestMutationGuardedByParent(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	run := func(t *testing.T) map[string]outcome {
		var out bytes.Buffer
		res, err := mutate(options{dir: "../..", manifest: "testkit/parentexample/app.yaml", pkg: "./testkit/parentexample/", run: "^TestParentApp$", ops: true}, &out)
		t.Log("\n" + out.String())
		if err != nil {
			t.Fatal(err)
		}
		return outcomes(res)
	}
	t.Run("VisibleUnder", func(t *testing.T) {
		t.Setenv("TESTKIT_BUG", "")
		got := run(t)
		// The notes' own role is narrower than the request's, so switching
		// it off shows the owner the notes on their own request.
		for _, name := range []string{"requests", "requests read", "requests tenant", "notes list", "notes role"} {
			if got[name] != caught {
				t.Errorf("%s was %s, want caught", name, got[name])
			}
		}
		for _, name := range []string{"comments tenant", "notes tenant"} {
			if got[name] != guardedByParent {
				t.Errorf("%s was %s, want guarded by parent", name, got[name])
			}
		}
		for name, o := range got {
			if o == missed {
				t.Errorf("%s was missed", name)
			}
		}
	})
	t.Run("plain Visible", func(t *testing.T) {
		t.Setenv("TESTKIT_BUG", "plain-visible")
		got := run(t)
		for _, name := range []string{"comments tenant", "notes tenant"} {
			if got[name] != missed {
				t.Errorf("%s was %s, want MISSED", name, got[name])
			}
		}
		for name, o := range got {
			if o == guardedByParent {
				t.Errorf("%s was guarded by parent, but nothing proves the parent confines the list", name)
			}
		}
	})
}
