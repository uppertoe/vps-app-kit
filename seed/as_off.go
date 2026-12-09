//go:build !kitseed && !kittest

package seed

// This build has no As, the function that makes a context act as a verified
// team and person for an offline seeding command. It is compiled only with
// -tags kitseed (go run -tags kitseed ./cmd/seed) or -tags kittest (go test),
// so that a program built without them cannot refer to it: a reference fails
// to compile with "undefined: seed.As". Add the tag to the seeding command
// alone, never to a Dockerfile, a build or GOFLAGS; kitlint refuses it there.
