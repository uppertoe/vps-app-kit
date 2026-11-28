// Package gateway reads the identity that the platform's sign-in gateway
// passes to an app.
//
// Caddy asks the gateway about every request to a gated route, naming the
// app and the role the route needs (import role "<app>" "<role>"). When the
// person holds that role, the gateway answers with these headers, which Caddy
// copies onto the request it forwards to the app, after deleting any copies
// the client sent:
//
//	Remote-User    the signed-in address
//	Remote-Email   the signed-in address
//	Remote-Roles   a comma-separated set: the roles the person holds in this
//	               app, such as "user" or "admin"
//
// The gateway's admin pages decide who holds each role: a domain group, a
// list, named people, a break-glass card, a network or guests. A role given
// to a network admits a request with no signed-in person, so Remote-Email is
// then empty and only Remote-Roles is set.
//
// The headers are trustworthy only because Caddy is the sole way into the
// container and Caddy replaces them. An app therefore reads them only on
// gated routes; on a public or webhook route the router deletes them before
// the handler runs (see package router).
package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
)

// RoleUser is the role every app has. The gateway admits a person who holds
// any of the app's roles wherever the user role is needed.
const RoleUser = "user"

// Header names, exported so tests and the dev stand-in use the same spelling.
const (
	HeaderUser  = "Remote-User"
	HeaderEmail = "Remote-Email"
	HeaderRoles = "Remote-Roles"
	// HeaderGroups is the header older gateways sent. The current gateway
	// sends it empty; it is deleted on public routes and never read.
	HeaderGroups = "Remote-Groups"
)

// RoleNameRe is the shape of a role name, as the gateway's manifest accepts
// it.
var RoleNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Identity is who the gateway says is making the request.
type Identity struct {
	// Email is the signed-in address, lower-cased. It is empty when the
	// request was admitted by a role given to a network, with nobody signed
	// in; see Named.
	Email string
	Name  string
	// Roles are the roles the person holds in this app, lower-cased, in the
	// order sent. A request admitted by the gateway always holds at least
	// one.
	Roles []string
	// Dev is true when the identity came from the local dev stand-in, which
	// exists only in binaries built with the "dev" tag.
	Dev bool
}

// Errors returned by FromRequest. Each means the request must be refused.
var (
	ErrNoIdentity     = errors.New("gateway: no identity on request")
	ErrRepeatedHeader = errors.New("gateway: identity header sent more than once")
	ErrBadRole        = errors.New("gateway: Remote-Roles holds a name that is not a role")
	ErrBadEmail       = errors.New("gateway: Remote-Email is not a single address")
)

// FromRequest parses the identity headers. It refuses a request that carries
// more than one value for any of them, rather than picking one: Caddy sets
// each exactly once, so a second value means something else added it.
func FromRequest(r *http.Request) (Identity, error) {
	for _, h := range []string{HeaderUser, HeaderEmail, HeaderRoles} {
		if len(r.Header.Values(h)) > 1 {
			return Identity{}, ErrRepeatedHeader
		}
	}
	email := strings.ToLower(strings.TrimSpace(r.Header.Get(HeaderEmail)))
	roles := strings.TrimSpace(r.Header.Get(HeaderRoles))
	if email == "" && roles == "" {
		if id, ok := devIdentity(r); ok {
			return id, nil
		}
		return Identity{}, ErrNoIdentity
	}
	return parse(email, strings.TrimSpace(r.Header.Get(HeaderUser)), roles)
}

func parse(email, name, roles string) (Identity, error) {
	if email != "" {
		if _, ok := domainOf(email); !ok {
			return Identity{}, ErrBadEmail
		}
	} else {
		// With nobody signed in there is nobody to name.
		name = ""
	}
	id := Identity{Email: email, Name: name}
	seen := map[string]bool{}
	for _, r := range strings.Split(roles, ",") {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "" {
			continue
		}
		if !RoleNameRe.MatchString(r) {
			return Identity{}, ErrBadRole
		}
		if !seen[r] {
			seen[r] = true
			id.Roles = append(id.Roles, r)
		}
	}
	if len(id.Roles) == 0 {
		// The gateway admits nobody to a role guard without a role.
		return Identity{}, ErrNoIdentity
	}
	return id, nil
}

// Named reports whether a person is signed in. It is false only when a role
// given to a network admitted the request.
func (id Identity) Named() bool { return id.Email != "" }

// HasRole reports whether the identity holds the role in this app. Any role
// satisfies the user role, as the gateway's own check does.
func (id Identity) HasRole(role string) bool {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		return false
	}
	for _, r := range id.Roles {
		if r == role {
			return true
		}
	}
	return role == RoleUser && len(id.Roles) > 0
}

// Domain returns the lower-cased domain of the address, or "" when nobody is
// signed in or the address does not parse as exactly one address.
func (id Identity) Domain() string {
	d, _ := domainOf(id.Email)
	return d
}

// AtDomain reports whether the address is at one of the given domains,
// compared exactly (a subdomain does not match).
func (id Identity) AtDomain(domains ...string) bool {
	d := id.Domain()
	if d == "" {
		return false
	}
	for _, want := range domains {
		if d == strings.ToLower(strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

// Display is the name to show, falling back to the address.
func (id Identity) Display() string {
	if id.Name != "" && !strings.Contains(id.Name, "@") {
		return id.Name
	}
	return id.Email
}

// domainOf accepts exactly one bare address with exactly one "@", so that
// "a@gmail.com@rch.org.au" or a display-name form is not read as a domain.
func domainOf(email string) (string, bool) {
	if email == "" {
		return "", false
	}
	a, err := mail.ParseAddress(email)
	if err != nil || a.Name != "" || !strings.EqualFold(a.Address, email) {
		return "", false
	}
	if strings.Count(a.Address, "@") != 1 {
		return "", false
	}
	at := strings.LastIndex(a.Address, "@")
	if at <= 0 || at == len(a.Address)-1 {
		return "", false
	}
	return strings.ToLower(a.Address[at+1:]), true
}

type ctxKey struct{}

// WithIdentity returns a context carrying id. The router calls it; handlers
// read the identity back with From.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// From returns the identity the router attached. ok is false on public and
// webhook routes, which carry none.
func From(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}

// StripHeaders deletes every identity header from r. The router calls it on
// public and webhook routes, so that a handler there can never read one.
func StripHeaders(r *http.Request) {
	for _, h := range []string{HeaderUser, HeaderEmail, HeaderRoles, HeaderGroups, "Remote-Name"} {
		r.Header.Del(h)
	}
}
