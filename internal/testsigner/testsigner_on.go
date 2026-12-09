//go:build kittest

// Package testsigner records that testkit.SignedIdentity is standing in for
// a gateway in the current test binary. A binary that is not built with
// -tags kittest never records it, so the answer in production is always no.
package testsigner

import "sync/atomic"

var on atomic.Int32

// Mark records that a test stands in for a gateway. The returned function
// ends it.
func Mark() (end func()) {
	on.Add(1)
	return func() { on.Add(-1) }
}

// Marked reports whether a test stands in for a gateway.
func Marked() bool { return on.Load() > 0 }
