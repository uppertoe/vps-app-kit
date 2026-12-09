//go:build kittest

package verified

import "context"

// MarkForTest is Mark for testkit, which builds contexts for an app's tests.
// It marks only in a binary built with -tags kittest, which the app's test
// command passes and kitlint refuses anywhere an image is built.
func MarkForTest(ctx context.Context, team, email, card string, roles []string) context.Context {
	return MarkPerson(Mark(ctx, team), email, card, roles)
}
