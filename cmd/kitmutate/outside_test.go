package main

import (
	"errors"
	"strings"
	"testing"
)

// A run that fails outside the matrix names the tests that failed, says why
// that usually happens, and points to the fix.
func TestOutsideMatrix(t *testing.T) {
	out := "--- FAIL: TestFunctionsNeedTheirGrant (0.00s)\n    store_test.go:60: AddFault without a grant: <nil>\n" +
		"--- FAIL: TestLoans (0.01s)\n    --- FAIL: TestLoans/returned (0.00s)\n        loans_test.go:9: a member returned a loan\nFAIL\n"
	r := classify(mutation{table: "loans", op: "edit"}, errors.New("exit status 1"), out, nil)
	if r.outcome != missed {
		t.Fatalf("%s", r.outcome)
	}
	for _, want := range []string{
		"with the edit check on loans switched off, TestFunctionsNeedTheirGrant, TestLoans failed, but not on the access matrix",
		"a test outside the matrix that checks package ownership's answers itself",
		"testkit.SkipInMutationRun(t)",
		"//go:build !ownership_mutate",
		docsOutside,
	} {
		if !strings.Contains(r.message, want) {
			t.Errorf("the message lacks %q:\n%s", want, r.message)
		}
	}
	// Without the test names, it still explains.
	r = classify(mutation{table: "loans"}, errors.New("exit status 2"), "panic: boom\n", nil)
	if !strings.Contains(r.message, "some tests failed, but not on the access matrix") {
		t.Errorf("%s", r.message)
	}
}
