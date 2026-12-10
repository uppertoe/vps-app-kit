package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A matrix with a column for the administrator in another team must catch
// a missing team condition, as well as a missing check on a table.
func TestMutationCatchesAMissingTeamCondition(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/teamexample/app.yaml", pkg: "./testkit/teamexample/", run: "^TestTeamMatrix$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	for _, table := range []string{"requests", "resources", "notes"} {
		if got[table+" team"] != caught {
			t.Errorf("the team condition on %s switched off was %v, want caught", table, got[table+" team"])
		}
	}
	for name, o := range got {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}

// Test the public runner and the file lookup mutation together. A failure
// to open or seed the store would say nothing about the matrix.
func TestMutationCatchesWrongTeamFile(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
	var out bytes.Buffer
	results, err := mutate(options{dir: "../..", manifest: "testkit/filesexample/app.yaml", pkg: "./testkit/filesexample", run: "^TestFilesMatrix$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.outcome == missed {
			t.Errorf("%s was missed", r.mutation)
		}
	}
	for table, action := range map[string]string{"requests": "request.read", "comments": "comment.read"} {
		want := "access matrix: `" + action + "` by outsider on owner's record was allowed"
		found := false
		for _, r := range results {
			if r.table == table && r.op == "team" && r.outcome == caught {
				found = strings.Contains(strings.Join(r.failures, "\n"), want)
			}
		}
		if !found {
			t.Errorf("disabling %s:team did not expose the other team's record: want %q", table, want)
		}
	}
}

// A handler error and ambiguous fixture markers give no evidence about
// access. A refused request that actually saved a marker does.
func TestFilesProbeFailureClassification(t *testing.T) {
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the fixture")
	}
	for _, tc := range []struct {
		bug, run, diagnostic string
		want                 outcome
	}{
		{"stale-error", "^TestFilesMatrix$/request.add/admin", "answered 500, expected 409", missed},
		{"signature-error", "^TestFilesMatrix$/request.add/admin", "answered 500, expected 401", missed},
		{"overlap", "^TestTwoFilesPassesACorrectApp$", "distinct markers that do not contain one another", missed},
		{"stale-write", "^TestFilesMatrix$/request.add/admin", "answered 409 but saved the record", caught},
	} {
		t.Run(tc.bug, func(t *testing.T) {
			out, err := goTest(options{dir: "../..", pkg: "./testkit/filesexample", run: tc.run}, append(mutation{}.env(), "MATRIX_FILES_BUG="+tc.bug), filepath.Join(t.TempDir(), "report"))
			got := classify(mutation{table: "requests", op: "team"}, err, out, nil)
			if err == nil || got.outcome != tc.want || !strings.Contains(out, tc.diagnostic) {
				t.Fatalf("wanted %s and %q, got %s: %v\n%s", tc.want, tc.diagnostic, got.outcome, err, out)
			}
		})
	}
}
