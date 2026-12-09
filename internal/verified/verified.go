// Package verified holds the team that the kit itself attached to a
// context: the router after it checked the gateway's signed assertion, and
// the job queue when it runs a job for the team stored with it.
//
// The package is under internal, so an app cannot import it, and the key is
// unexported, so an app cannot build a context that carries a value here.
// gateway.WithIdentity is public and an app could call it with any team;
// the team handle in package ownership therefore reads the team from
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

// Mark returns ctx carrying team as verified. An empty team is a
// verified absence: the context names no team.
func Mark(ctx context.Context, team string) context.Context {
	return context.WithValue(ctx, key{}, &mark{team: team})
}

// mark holds the verified team. It is a pointer so that each Mark has an
// identity that Token can report.
type mark struct{ team string }

// Token identifies the Mark that ctx descends from: every context derived
// from one Mark returns the same token, and a new Mark returns another. It is
// nil when nothing marked ctx. The team stores use it to see that a call
// already holds a handle for this request or job.
func Token(ctx context.Context) any {
	m, ok := ctx.Value(key{}).(*mark)
	if !ok {
		return nil
	}
	return m
}

// Team returns the verified team. ok is false when nothing verified one
// was attached, and the team is "" when the context verifiably names none.
func Team(ctx context.Context) (team string, ok bool) {
	m, ok := ctx.Value(key{}).(*mark)
	if !ok {
		return "", false
	}
	return m.team, true
}

type personKey struct{}

type person struct {
	email, card string
	roles       []string
}

// MarkPerson returns ctx carrying the person the router verified: the
// signed-in address, the label of the break-glass card whose session made the
// request (which names no address, so one of the two is empty), and the roles
// held. The card is verified with the person because a card changes how a
// role counts: it holds one role and never passes on a person's role.
func MarkPerson(ctx context.Context, email, card string, roles []string) context.Context {
	return context.WithValue(ctx, personKey{}, person{email, card, append([]string(nil), roles...)})
}

// Person returns the verified address, card label and roles. ok is false
// when nothing verified a person was attached.
func Person(ctx context.Context) (email, card string, roles []string, ok bool) {
	p, ok := ctx.Value(personKey{}).(person)
	return p.email, p.card, append([]string(nil), p.roles...), ok
}

type jobKey struct{}

// MarkJob returns ctx marked as the context of a job the queue is running.
// The store of each team's file reads it to hold jobs to a share of the open
// handles. Only the queue marks it, so an app cannot claim to be a job.
func MarkJob(ctx context.Context) context.Context { return context.WithValue(ctx, jobKey{}, true) }

// IsJob reports whether ctx is the context of a running job.
func IsJob(ctx context.Context) bool { v, _ := ctx.Value(jobKey{}).(bool); return v }

// Lifecycle is the key to the team store's operations that take a team
// identifier as a parameter: counting a team's records, removing its file and
// burying or reviving it. Only packages under this module can name the type,
// so an app cannot call them with a team of its choice. ownership and teams
// hold it for the coordinator's lifecycle handler.
type Lifecycle struct{ _ struct{} }

// LifecycleKey is the one value of Lifecycle.
var LifecycleKey = Lifecycle{}
