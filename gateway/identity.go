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
//	Remote-Tenant  the tenant the person acts in, such as a workspace, when
//	               the gateway assigns one; read only through TenantFrom,
//	               which the router calls only once package ownership has
//	               loaded an app.yaml that declares tenancy
//
// The gateway's admin pages decide who holds each role: a domain group, a
// list, named people, a break-glass card, a network or guests. A role given
// to a network admits a request with no signed-in person, so Remote-Email is
// then empty and only Remote-Roles is set. A break-glass card's session sends
// "breakglass:<the card's label>" in Remote-Email and Remote-User, which is
// not an address: the kit reads it as a card, with no address, holding one
// role, user or one of the app's card roles.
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
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// RoleUser is the role every app has. The gateway admits a person who holds
// any of the app's roles wherever the user role is needed.
const RoleUser = "user"

// Header names, exported so tests and the dev stand-in use the same spelling.
const (
	HeaderUser  = "Remote-User"
	HeaderEmail = "Remote-Email"
	HeaderRoles = "Remote-Roles"
	// HeaderTenant names the tenant the person acts in. Only the gateway
	// sets it, and the guard snippets delete any copy the client sent.
	HeaderTenant = "Remote-Tenant"
	// HeaderGroups is the header older gateways sent. The current gateway
	// sends it empty; it is deleted on public routes and never read.
	HeaderGroups = "Remote-Groups"
)

// RoleNameRe is the shape of a role name, as the gateway's manifest accepts
// it.
var RoleNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// TenantRe is the shape of a tenant identifier: an opaque lower-case name
// the gateway assigns, never one a person types. It begins with a letter,
// so that no identifier can be read as a number: a column with numeric
// affinity would store "100", "0100" and "1e2" as the same value. ValidTenant
// also refuses the words SQLite may read as a number.
var TenantRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ValidTenant reports whether s is a tenant identifier.
func ValidTenant(s string) bool {
	switch s {
	case "inf", "infinity", "nan":
		return false
	}
	return TenantRe.MatchString(s)
}

// Identity is who the gateway says is making the request.
type Identity struct {
	// Email is the signed-in address, lower-cased. It is empty when the
	// request was admitted by a role given to a network, with nobody signed
	// in, and for a break-glass card; see Named.
	Email string
	Name  string
	// Card is the label of the break-glass card whose session made the
	// request, or "". A card names no person: it holds exactly one role, the
	// user role or a card role, Named is false, and the label must never be
	// stored as an address.
	Card string
	// Roles are the roles the person holds in this app, lower-cased, in the
	// order sent. A request admitted by the gateway always holds at least
	// one.
	Roles []string
	// Tenant is the tenant the gateway says the person acts in, such as a
	// workspace, or "" when it names none. It comes only from the gateway;
	// package ownership confines a tenanted table's records to it.
	Tenant string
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
	ErrBadTenant      = errors.New("gateway: Remote-Tenant is not a tenant identifier")
)

// cardPrefix marks a break-glass card's session in Remote-Email.
const cardPrefix = "breakglass:"

// FromRequest parses the identity headers. It refuses a request that carries
// more than one value for any of them, rather than picking one: Caddy sets
// each exactly once, so a second value means something else added it.
//
// It never reads Remote-Tenant, so an app that declares no tenancy is
// unaffected by it; the router reads the tenant with TenantFrom only for an
// app that does.
func FromRequest(r *http.Request) (Identity, error) {
	for _, h := range []string{HeaderUser, HeaderEmail, HeaderRoles} {
		if len(r.Header.Values(h)) > 1 {
			return Identity{}, ErrRepeatedHeader
		}
	}
	raw := strings.TrimSpace(r.Header.Get(HeaderEmail))
	roles := strings.TrimSpace(r.Header.Get(HeaderRoles))
	if raw == "" && roles == "" {
		if id, ok := devIdentity(r); ok {
			return id, nil
		}
		return Identity{}, ErrNoIdentity
	}
	if len(raw) >= len(cardPrefix) && strings.EqualFold(raw[:len(cardPrefix)], cardPrefix) {
		return parseCard(strings.TrimSpace(raw[len(cardPrefix):]), roles)
	}
	return parse(strings.ToLower(raw), strings.TrimSpace(r.Header.Get(HeaderUser)), roles)
}

// parseCard reads a break-glass card's session. The gateway gives a card
// exactly one role in the one app it opens: the user role, or one of the
// app's card roles. More or fewer means the headers did not come from the
// gateway.
//
// The label is accepted on the gateway's own rule for a card's label (no @,
// comma or control character), so every card the gateway issues is read;
// the gateway caps labels at 200 characters.
func parseCard(label, roles string) (Identity, error) {
	if label == "" || utf8.RuneCountInString(label) > 200 || !utf8.ValidString(label) {
		return Identity{}, ErrBadEmail
	}
	for _, c := range label {
		if c == '@' || c == ',' || unicode.IsControl(c) {
			return Identity{}, ErrBadEmail
		}
	}
	id, err := parse("", "", roles)
	if err != nil {
		return Identity{}, err
	}
	if len(id.Roles) != 1 {
		return Identity{}, ErrBadRole
	}
	id.Card = label
	return id, nil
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

// Named reports whether a person is signed in. It is false when a role given
// to a network admitted the request, and for a break-glass card.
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

// tenancy records that the app declares tenancy. It is set once and never
// cleared.
var tenancy atomic.Bool

// RequireTenancy records that the app declares tenancy, so that the router
// reads the tenant from Remote-Tenant on every gated route. ownership.New
// calls it when app.yaml declares tenancy, so an app has nothing to set by
// hand, and an app without tenancy never reads the header. Calling it in an
// app without tenancy changes nothing but the reading of a header that app
// never uses.
func RequireTenancy() { tenancy.Store(true) }

// TenancyRequired reports whether RequireTenancy has been called.
func TenancyRequired() bool { return tenancy.Load() }

// TenantFrom reads the tenant the gateway named in Remote-Tenant, or "" when
// it named none. It refuses a repeated header and a value that is not a
// tenant identifier. The router calls it on a gated route, after
// FromRequest has admitted the request, once TenancyRequired is true.
func TenantFrom(r *http.Request) (string, error) {
	if len(r.Header.Values(HeaderTenant)) > 1 {
		return "", ErrRepeatedHeader
	}
	t := strings.TrimSpace(r.Header.Get(HeaderTenant))
	if t != "" && !ValidTenant(t) {
		return "", ErrBadTenant
	}
	return t, nil
}

// ErrNoTenantKey means TenantKey was asked for a key for an identity with
// no tenant in an app that declares tenancy. Every such identity would share
// one key, so the cache must not be used for it.
var ErrNoTenantKey = errors.New("gateway: the app declares tenancy, and the identity names no tenant to key the cache by")

// TenantKey returns a key for a cache or any other store kept outside the
// database, prefixed with the identity's tenant, so that one tenant's
// cached answer is never served to another. The parts are joined with a
// separator no tenant identifier can contain.
//
// In an app that declares tenancy (TenancyRequired), an identity with no
// tenant answers ErrNoTenantKey rather than a key every such identity would
// share: answer the request without the cache.
func (id Identity) TenantKey(parts ...string) (string, error) {
	if id.Tenant == "" && TenancyRequired() {
		return "", ErrNoTenantKey
	}
	return "tenant=" + id.Tenant + "\x1f" + strings.Join(parts, "\x1f"), nil
}

// IsCard reports whether a break-glass card's session made the request.
func (id Identity) IsCard() bool { return id.Card != "" }

// Display is the name to show, falling back to the address, or the card's
// label for a break-glass card.
func (id Identity) Display() string {
	if id.Card != "" {
		return id.Card
	}
	if id.Name != "" && !strings.Contains(id.Name, "@") {
		return id.Name
	}
	return id.Email
}

// domainOf accepts exactly one bare address with exactly one "@", so that
// "a@gmail.com@example.org" or a display-name form is not read as a domain.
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
	for _, h := range []string{HeaderUser, HeaderEmail, HeaderRoles, HeaderGroups, HeaderTenant, "Remote-Name"} {
		r.Header.Del(h)
	}
}
