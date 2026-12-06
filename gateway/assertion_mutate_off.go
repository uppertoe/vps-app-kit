//go:build !ownership_mutate

package gateway

// signatureSwitchedOff reports whether the mutation run has switched off the
// assertion's signature check. Outside that build it never has.
func signatureSwitchedOff() bool { return false }

// noteSignatureMutation records, in the mutation build, that the signature
// check was reached. Outside that build it does nothing.
func noteSignatureMutation(bool) {}
