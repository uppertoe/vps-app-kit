package testkit

import "testing"

// In the mutation build the helper skips the test; in every other build the
// test runs on.
func TestSkipInMutationRun(t *testing.T) {
	ran := false
	t.Run("own check", func(t *testing.T) {
		SkipInMutationRun(t)
		ran = true
	})
	if ran == MutationBuild {
		t.Errorf("ran=%v in a build where MutationBuild=%v", ran, MutationBuild)
	}
}
