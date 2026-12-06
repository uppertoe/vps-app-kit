package main

import (
	"bytes"
	"os"
	"testing"
)

// A matrix with a column for the administrator in another tenant must catch
// a missing tenant condition, as well as a missing check on a table.
func TestMutationCatchesAMissingTenantCondition(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/tenantexample/app.yaml", pkg: "./testkit/tenantexample/", run: "^TestTenantMatrix$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	if got["requests tenant"] != caught {
		t.Errorf("the tenant condition switched off was %v, want caught", got["requests tenant"])
	}
	for name, o := range got {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}
