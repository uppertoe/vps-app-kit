package testkit

import "testing"

// SkipInMutationRun skips the test in the ownership_mutate build. Call it at
// the start of a test, outside the access matrix, that checks package
// ownership's answers itself, such as a store test that expects a refusal
// or ErrNoGrant:
//
//	func TestFunctionsNeedTheirGrant(t *testing.T) {
//		testkit.SkipInMutationRun(t)
//		...
//	}
//
// kitmutate runs every test with one check switched off, and requires the
// run to fail on the access matrix. A test of its own that fails there as
// well proves nothing about the matrix, so kitmutate reports the run as
// MISSED. Only the matrix may exercise the ownership checks in that build.
// A file whose tests all check ownership may instead carry the build
// constraint //go:build !ownership_mutate.
func SkipInMutationRun(t testing.TB) {
	t.Helper()
	if MutationBuild {
		t.Skip("checks package ownership's answers itself, which the mutation run switches off; only the access matrix runs there")
	}
}
