//go:build !kittest

// Package testsigner records that testkit.SignedIdentity is standing in for
// a gateway in the current test binary. A binary that is not built with
// -tags kittest never records it, so the answer in production is always no.
package testsigner

// Mark records nothing outside a kittest build.
func Mark() (end func()) { return func() {} }

// Marked is false outside a kittest build.
func Marked() bool { return false }
