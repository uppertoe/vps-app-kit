//go:build !ownership_mutate

package testkit

// MutationBuild is true when the tests run in the ownership_mutate build,
// in which cmd/kitmutate switches package ownership's checks off one at a
// time.
const MutationBuild = false
