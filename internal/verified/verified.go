// Package verified holds the team that the kit itself attached to a
// context: the router after it checked the gateway's signed assertion, and
// the job queue when it runs a job for the tenant stored with it.
//
// The package is under internal, so an app cannot import it, and the key is
// unexported, so an app cannot build a context that carries a value here.
// gateway.WithIdentity is public and an app could call it with any tenant;
// the team handle in package ownership therefore reads the tenant from
// here and never from the identity. It reads the person (the address and
// the roles) from here too, so that an identity built by app code cannot
// act as another person in the same team.
//
// What this protects against, and what it does not. These checks stop an
// honest but mistaken app author, often an AI model, from reaching another
// team's data by accident. They cannot stop a hostile author, who controls
// their own binary and can change anything inside it. Hostile apps are
// contained by Machine: separate containers, per-app data, and the
// deploy-time image policy. Do not build more in-process machinery here to
// close that gap.
package verified

import "context"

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

type personKey struct{}

type person struct {
	email string
	roles []string
}

// MarkPerson returns ctx carrying the person the router verified: the
// signed-in address and the roles held.
func MarkPerson(ctx context.Context, email string, roles []string) context.Context {
	return context.WithValue(ctx, personKey{}, person{email, append([]string(nil), roles...)})
}

// Person returns the verified address and roles. ok is false when nothing
// verified a person was attached.
func Person(ctx context.Context) (email string, roles []string, ok bool) {
	p, ok := ctx.Value(personKey{}).(person)
	return p.email, append([]string(nil), p.roles...), ok
}
