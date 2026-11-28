// Package access defines the only access levels a route can have.
//
// Each level corresponds to exactly one Caddy guard from the gateway's
// snippet catalogue (apps/auth/auth.caddy in a server repo), so the app's own
// check and Caddy's check ask the same question:
//
//	Public(reason)    strip_public                 anyone; the app receives no identity
//	Webhook(reason)   strip_public                 a signed delivery; no identity
//	Role(name)        import role "<app>" "<name>" a person who holds the role in the app
//
// The gateway's admin pages decide who holds each role: a domain group such
// as everyone at rch.org.au, a list, named people, a break-glass card or
// guests. Every app has the user role; any other role is declared under
// roles in app.yaml. A person who holds any of the app's roles also passes
// Role("user").
//
// A level can be made only by these constructors, so a route without a
// level, or with a level outside this list, does not compile.
package access

import (
	"fmt"
	"strings"

	"github.com/uppertoe/vps-app-kit/gateway"
)

type kind int

const (
	kindPublic kind = iota + 1
	kindWebhook
	kindRole
)

// Level is a route's access level. The zero Level is invalid and the router
// refuses it.
type Level struct {
	k      kind
	role   string
	reason string
}

// Public admits anyone. The reason is required: it becomes the
// "scaffold-lint" marker in the generated Caddy snippet and the server's
// who-can-reach-what table.
func Public(reason string) Level { return Level{k: kindPublic, reason: mustReason(reason)} }

// Webhook admits deliveries from an outside service. The route must verify a
// signature (package webhook); the gateway is not involved.
func Webhook(reason string) Level { return Level{k: kindWebhook, reason: mustReason(reason)} }

// Role admits a signed-in person who holds the role in this app. Role("user")
// admits anyone who holds any of the app's roles.
//
// The app's own check also requires a signed-in person. A role the gateway's
// admin pages give to a network admits a request with nobody signed in; such
// a request passes Caddy but is refused here, because a handler that keys
// data by the person's address would otherwise act for nobody.
func Role(name string) Level {
	n := strings.ToLower(strings.TrimSpace(name))
	if !gateway.RoleNameRe.MatchString(n) {
		panic(fmt.Sprintf("access: %q is not a role name: lower-case letters, digits, - and _", name))
	}
	return Level{k: kindRole, role: n}
}

func mustReason(r string) string {
	r = strings.TrimSpace(r)
	if r == "" || strings.ContainsAny(r, "{}\"\r\n") {
		panic(fmt.Sprintf("access: a public or webhook route needs a one-line reason without braces or quotes, got %q", r))
	}
	return r
}

// Valid reports whether the level came from a constructor.
func (l Level) Valid() bool { return l.k != 0 }

// Anonymous reports whether the route carries no identity (Public, Webhook).
func (l Level) Anonymous() bool { return l.k == kindPublic || l.k == kindWebhook }

// IsWebhook reports whether the route is a webhook.
func (l Level) IsWebhook() bool { return l.k == kindWebhook }

// Reason is the public or webhook route's stated reason.
func (l Level) Reason() string { return l.reason }

// RoleName is the role a Role level needs, or "" for any other level.
func (l Level) RoleName() string { return l.role }

// Allows is the app's own check, made on every request to a gated route.
func (l Level) Allows(id gateway.Identity) bool {
	return l.k == kindRole && id.Named() && id.HasRole(l.role)
}

// Equal reports whether two levels admit the same people.
func (l Level) Equal(o Level) bool { return l.k == o.k && l.role == o.role }

// String describes the level for route listings and error messages.
func (l Level) String() string {
	switch l.k {
	case kindPublic:
		return "public (" + l.reason + ")"
	case kindWebhook:
		return "webhook (" + l.reason + ")"
	case kindRole:
		return "role " + l.role
	}
	return "invalid"
}

// CaddyLines returns the body of the Caddy handle block that enforces the
// level in front of upstream (host:port), one line per element, unindented.
// app is the app's name in the gateway's role manifest.
func (l Level) CaddyLines(app, upstream string, maxWebhookBytes int64) []string {
	switch l.k {
	case kindPublic:
		return []string{
			"reverse_proxy " + upstream + " {",
			"\timport strip_public",
			"}",
		}
	case kindWebhook:
		return []string{
			"request_body {",
			fmt.Sprintf("\tmax_size %d", maxWebhookBytes),
			"}",
			"reverse_proxy " + upstream + " {",
			"\timport strip_public",
			"}",
		}
	case kindRole:
		return []string{fmt.Sprintf("import role %q %q %s", app, l.role, upstream)}
	}
	panic("access: invalid level")
}
