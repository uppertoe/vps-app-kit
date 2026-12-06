//go:build !ownership_mutate

package ownership

// disabled reports whether the mutation run has switched off the checks on
// the table. Outside that build it never has.
func disabled(string) bool { return false }

func guardMutation() {}
