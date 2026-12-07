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
	for _, table := range []string{"requests", "resources", "notes"} {
		if got[table+" tenant"] != caught {
			t.Errorf("the tenant condition on %s switched off was %v, want caught", table, got[table+" tenant"])
		}
	}
	for name, o := range got {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}

// Workspaces C4: with the tenant condition switched off, the Owner's own
// address in the other tenant is among those who reached a record they
// would have been refused, and the report names its workspace.
func TestMutationNamesTheOwnerInAnotherTenant(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/tenantexample/app.yaml", pkg: "./testkit/tenantexample/", run: "^TestTenantMatrix$", ops: true}, &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.String() != "requests tenant" {
			continue
		}
		if r.outcome != caught {
			t.Errorf("requests tenant was %s, want caught", r.outcome)
		}
		for _, w := range r.widened {
			if w == "owner@example.org in tenant-b" {
				return
			}
		}
		t.Fatalf("requests tenant widened %v; want the Owner's address in tenant-b among them", r.widened)
	}
	t.Fatalf("no requests tenant run:\n%s", out.String())
}
