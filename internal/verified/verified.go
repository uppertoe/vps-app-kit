// Package verified holds the team that the kit itself attached to a
// context: the router after it checked the gateway's signed assertion, and
// the job queue when it runs a job for the tenant stored with it.
//
// The package is under internal, so an app cannot import it, and the key is
// unexported, so an app cannot build a context that carries a value here.
// gateway.WithIdentity is public and an app could call it with any tenant;
// the team handle in package ownership therefore reads the tenant from
// here and never from the identity.
package verified

import (
	"context"
	"testing"
)

type key struct{}

// Mark returns ctx carrying tenant as verified. An empty tenant is a
// verified absence: the context names no team.
func Mark(ctx context.Context, tenant string) context.Context {
	return context.WithValue(ctx, key{}, tenant)
}

// Team returns the verified tenant. ok is false when nothing verified one
// was attached, and the tenant is "" when the context verifiably names none.
func Team(ctx context.Context) (tenant string, ok bool) {
	t, ok := ctx.Value(key{}).(string)
	return t, ok
}

// MarkForTest is Mark for testkit, which builds contexts for an app's tests.
// In any program that is not a test binary it marks nothing, so a binary
// that imports testkit by mistake can never attach a team it was not given:
// the context then names no team, and the handle refuses it.
func MarkForTest(ctx context.Context, tenant string) context.Context {
	if !testing.Testing() {
		return ctx
	}
	return Mark(ctx, tenant)
}
