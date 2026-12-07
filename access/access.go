// Package access defines the only access levels a route can have.
//
// Each level corresponds to exactly one Caddy guard from the gateway's
// snippet catalogue (apps/auth/auth.caddy in a server repo), so the app's own
// check and Caddy's check ask the same question:
//
//	Public(reason)    strip_public                 anyone; the app receives no identity
//	Webhook(reason)   strip_public                 a signed delivery; no identity
//	Role(name)        import role "<app>" "<name>" a person who holds the role in the app
//	UserOrNetwork()   import role "<app>" "user"   as Role("user"), and also a request
//	                                               the gateway admitted by network
//	CardRole(name)    import role "<app>" "<name>" a break-glass card holding the card
//	                                               role, and anyone holding an ordinary role
//
// The gateway's admin pages decide who holds each role: a domain group such
// as everyone at example.org, a list, named people, a break-glass card or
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
	kindUserOrNetwork
	kindCardRole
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

// UserOrNetwork admits whoever Role("user") admits, and also a request that
// carries no address: one the gateway admitted because a network holds the
// app's user role, with nobody signed in, or a break-glass card's session. Caddy's guard is the same as Role("user")'s; only the
// app's own check is wider.
//
// Use it only on routes whose handlers work without an address. On such a
// request gateway.From returns an Identity whose Named is false, so the
// handler must not key data by the address: it identifies the device with a
// cookie from package device instead, or shows only what everyone with the
// user role may see. A network holds only the user role, so there is no
// network variant of any other role, and a request with nobody signed in is
// admitted only when its roles are exactly the user role.
//
// The same browser can arrive unnamed and then named, before and after
// someone signs in on it, so key what belongs to the device on the device
// cookie, never on whether an address is present.
func UserOrNetwork() Level { return Level{k: kindUserOrNetwork, role: gateway.RoleUser} }

// CardRole admits a break-glass card whose role is name, a card role the app
// declares under roles in app.yaml with card: true. A card role is the
// gateway's lowest tier: the path also admits anyone the gateway admits with
// any ordinary role in the app, a request admitted by a network included.
// So CardRole("emergency") admits the emergency card, a card holding the
// user role, every signed-in holder of any of the app's ordinary roles, and
// the organisation's network.
//
// A card names nobody, so handlers on these routes must work without an
// address, as on UserOrNetwork routes. A card role is never held by a
// person, and a card with a card role passes no other level.
func CardRole(name string) Level {
	n := strings.ToLower(strings.TrimSpace(name))
	if !gateway.RoleNameRe.MatchString(n) || n == gateway.RoleUser {
		panic(fmt.Sprintf("access: %q is not a card role name: lower-case letters, digits, - and _, and not user", name))
	}
	return Level{k: kindCardRole, role: n}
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

// AdmitsCards reports whether the app's own check can admit a break-glass
// card on this level (UserOrNetwork and CardRole), so that a card's landing
// page may be one of its paths.
func (l Level) AdmitsCards() bool { return l.k == kindUserOrNetwork || l.k == kindCardRole }

// IsCardRole reports whether the level is a CardRole.
func (l Level) IsCardRole() bool { return l.k == kindCardRole }

// RoleName is the role a Role, UserOrNetwork or CardRole level names in its
// Caddy guard (the user role for UserOrNetwork), or "" for any other level.
func (l Level) RoleName() string { return l.role }

// Allows is the app's own check, made on every request to a gated route.
func (l Level) Allows(id gateway.Identity) bool {
	switch l.k {
	case kindRole:
		return id.Named() && id.HasRole(l.role)
	case kindCardRole:
		switch {
		case id.IsCard():
			// As at the gateway: the card that holds this role, and a card
			// that holds the user role, which is an ordinary role.
			return len(id.Roles) == 1 && (id.Roles[0] == l.role || id.Roles[0] == gateway.RoleUser)
		case id.Named():
			// The gateway never gives a card role to a person, so a person
			// passes on any ordinary role. Holding only this card role
			// would mean the headers did not come from the gateway.
			for _, r := range id.Roles {
				if r != l.role {
					return true
				}
			}
			return false
		default:
			return len(id.Roles) == 1 && id.Roles[0] == gateway.RoleUser
		}
	case kindUserOrNetwork:
		if id.Named() {
			return id.HasRole(gateway.RoleUser)
		}
		// A network holds the user role and nothing else, so a request with
		// nobody signed in and any other role did not come from the gateway.
		return len(id.Roles) == 1 && id.Roles[0] == gateway.RoleUser
	}
	return false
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
	case kindUserOrNetwork:
		return "role user or network"
	case kindCardRole:
		return "card role " + l.role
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
	case kindRole, kindUserOrNetwork, kindCardRole:
		return []string{fmt.Sprintf("import role %q %q %s", app, l.role, upstream)}
	}
	panic("access: invalid level")
}

// ParseLevel reads a level as String writes it, such as "role admin",
// "role user or network", "card role night" or "public (the landing page)",
// so a tool that reads an app's route table (the app's -routes flag) can
// compare the levels it declares. It refuses anything else.
func ParseLevel(s string) (Level, error) {
	s = strings.TrimSpace(s)
	reasoned := func(prefix string, k kind) (Level, bool) {
		rest, ok := strings.CutPrefix(s, prefix+" (")
		if !ok || !strings.HasSuffix(rest, ")") {
			return Level{}, false
		}
		r := strings.TrimSpace(strings.TrimSuffix(rest, ")"))
		if r == "" || strings.ContainsAny(r, "{}\"\r\n") {
			return Level{}, false
		}
		return Level{k: k, reason: r}, true
	}
	if l, ok := reasoned("public", kindPublic); ok {
		return l, nil
	}
	if l, ok := reasoned("webhook", kindWebhook); ok {
		return l, nil
	}
	if s == "role user or network" {
		return UserOrNetwork(), nil
	}
	if rest, ok := strings.CutPrefix(s, "card role "); ok {
		n := strings.TrimSpace(rest)
		if gateway.RoleNameRe.MatchString(n) && n != gateway.RoleUser && !strings.ContainsAny(n, " \t") {
			return Level{k: kindCardRole, role: n}, nil
		}
		return Level{}, fmt.Errorf("access: %q is not an access level", s)
	}
	if rest, ok := strings.CutPrefix(s, "role "); ok {
		n := strings.TrimSpace(rest)
		if gateway.RoleNameRe.MatchString(n) && !strings.ContainsAny(n, " \t") {
			return Level{k: kindRole, role: n}, nil
		}
	}
	return Level{}, fmt.Errorf("access: %q is not an access level", s)
}

// Admits reports whether the level lets the identity past both Caddy's
// guard and the app's own check: everyone for Public and Webhook, and
// Allows for every other level.
func (l Level) Admits(id gateway.Identity) bool {
	if l.Anonymous() {
		return true
	}
	return l.Allows(id)
}
