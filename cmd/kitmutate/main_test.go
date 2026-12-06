package main

import (
	"bytes"
	"os"
	"testing"
)

// The end-to-end run builds and runs testkit's example app several times,
// so it runs in the kit's mutation workflow (KIT_MUTATION_E2E=1), weekly
// and on each release, rather than on every push.
func TestMutationCatchesEachTable(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/testdata/app.yaml", pkg: "./testkit/", run: "^TestExampleApp$"}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 {
		t.Fatalf("%d tables, want drafts and notes", len(res))
	}
	for _, r := range res {
		if !r.caught {
			t.Errorf("%s was not caught", r.table)
		}
	}
	// A run whose tests hold no matrix passes with every check off, and
	// kitmutate must say that it missed.
	res, err = mutate(options{dir: "../..", manifest: "testkit/testdata/app.yaml", pkg: "./testkit/", run: "^TestIdentities$"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.caught {
			t.Errorf("%s was reported caught by tests that hold no matrix", r.table)
		}
	}
}

func TestTables(t *testing.T) {
	m := mustManifest(t)
	got := tables(m)
	if len(got) != 1 || got[0] != "drafts" {
		t.Fatalf("%v; a table public both ways has no check to switch off", got)
	}
}
