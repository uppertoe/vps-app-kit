package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestMutationCatchesAssignmentMistakes(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	results, err := mutate(options{dir: "../..", manifest: "testkit/assignedexample/app.yaml", pkg: "./testkit/assignedexample", run: "^TestAssignedMatrix$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"assignee": "role:volunteer", "assignee-role": "by owner", "edit-own": "`request.confirm`"}
	for _, r := range results {
		if r.outcome == missed {
			t.Errorf("%s was missed", r.mutation)
		}
		if witness, ok := want[r.op]; ok && r.table == "requests" {
			if r.outcome != caught || !strings.Contains(strings.Join(r.failures, "\n"), witness) {
				t.Errorf("%s did not fail the expected matrix cell: %+v", r.mutation, r)
			}
			if r.op == "assignee" || r.op == "assignee-role" {
				if !strings.Contains(strings.Join(r.failures, "\n"), "`comment.read`") {
					t.Errorf("%s passed the child read matrix", r.mutation)
				}
			}
			delete(want, r.op)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing assignment mutations: %v", want)
	}
}
