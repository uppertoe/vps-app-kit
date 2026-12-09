//go:build !kittest && !kitseed

package verified

import "context"

// MarkForTest is Mark and MarkPerson for testkit, which builds contexts for an app's tests.
// Without -tags kittest it marks nothing, and a team it is asked to mark
// stops the program, so that a binary that ships can never attach a team it
// was not given, and a test run without the tag says what to add.
//
// The gate is a build tag, and not testing.Testing, because a program can
// make testing.Testing true (an -X linker flag on testing.testBinary, or a
// test binary built with go test -c and run as the app). A tag is fixed when
// the program is compiled, and nothing in a running program can set it.
func MarkForTest(ctx context.Context, team, email, card string, roles []string) context.Context {
	if team == "" && email == "" && card == "" && len(roles) == 0 {
		return ctx
	}
	panic("testkit marks a verified team and person only in a test built with the kittest tag: run go test -tags kittest ./...")
}
