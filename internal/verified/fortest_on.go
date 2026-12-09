//go:build kittest

package verified

import "context"

// MarkForTest is Mark for testkit, which builds contexts for an app's tests.
// It marks only in a binary built with -tags kittest, which the app's test
// command passes and kitlint refuses anywhere an image is built.
func MarkForTest(ctx context.Context, tenant, email string, roles []string) context.Context {
	return MarkPerson(Mark(ctx, tenant), email, roles)
}
