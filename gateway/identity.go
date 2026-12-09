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
//	Remote-Assertion
//	               a short-lived token the gateway signs, whose claims repeat
//	               the three headers above for this app (see assertion.go)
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
// the handler runs (see package router). With GATEWAY_ASSERTION set to
// enforce, the router also refuses a gated request unless Remote-Assertion
// verifies against the gateway's published keys and repeats the headers
// exactly, so a request that reaches the container some other way cannot
// pass as anyone (see Verifier).
package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"strconv"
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
	// HeaderTenant is the name that Interlock gave the team header before
	// it renamed team. It is never read. The gateway signs the team as the
	// assertion's team claim instead, and the router deletes any
	// Remote-Tenant a request carries on every route, so a copy sent by a
	// client, or left empty by a proxy, can never name a team.
	HeaderTenant = "Remote-Tenant"
	// HeaderTeam is the same header under the name that Interlock's rename
	// gave it, and is treated the same way. Interlock sends no team header
	// at all, so the name is never read and is deleted on every route.
	HeaderTeam = "Remote-Team"
	// HeaderGroups is the header older gateways sent. The current gateway
	// sends it empty; it is deleted on public routes and never read.
	HeaderGroups = "Remote-Groups"
)

// RoleNameRe is the shape of a role name, as the gateway's manifest accepts
// it.
var RoleNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// TeamRe is the shape of a team identifier: an opaque lower-case name
// the gateway assigns, never one a person types. It begins with a letter,
// so that no identifier can be read as a number: a column with numeric
// affinity would store "100", "0100" and "1e2" as the same value. ValidTeam
// also refuses the words SQLite may read as a number.
var TeamRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ValidTeam reports whether s is a team identifier.
func ValidTeam(s string) bool {
	switch s {
	case "inf", "infinity", "nan":
		return false
	}
	return TeamRe.MatchString(s)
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
	// Reader is the kind of reader the gateway admitted, from the signed
	// assertion: person, network or card. It is empty when the assertion
	// was not checked or did not verify.
	Reader string
	// Team is the team the gateway says the person acts in, such as a
	// team, or "" when it names none. It comes only from the gateway;
	// package ownership confines a team-scoped table's records to it.
	Team string
	// Tenant is Team under its old name. WithIdentity makes the two agree:
	// an identity that sets only one has both, and one that sets two
	// different values names no team.
	//
	// Deprecated: use Team. Removed in v0.30.0.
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
	ErrBadTeam        = errors.New("gateway: the signed team claim is not a team identifier")
	// ErrTeamClaimsDiffer is an ErrBadTeam: the assertion carries both a
	// team and a tenant claim and they do not agree.
	ErrTeamClaimsDiffer = fmt.Errorf("%w: the team and tenant claims differ", ErrBadTeam)
)

// cardPrefix marks a break-glass card's session in Remote-Email.
const cardPrefix = "breakglass:"

// FromRequest parses the identity headers. It refuses a request that carries
// more than one value for any of them, rather than picking one: Caddy sets
// each exactly once, so a second value means something else added it.
//
// It never reads a team. The router takes the team from the verified
// assertion (Assertion.Team), and only for an app that declares teams.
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

// teams records that the app declares teams. It is set once and never
// cleared.
var teams atomic.Bool

// EnvSendsTeam names the server setting that says the server's gateway signs
// a team claim for this app. Machine sets it, to "true", for an app whose
// snippet carries the team marker.
const EnvSendsTeam = "GATEWAY_SENDS_TEAM"

// EnvSendsTenant is the setting's name before the rename, read as well as
// EnvSendsTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use EnvSendsTeam. Removed in v0.30.0.
const EnvSendsTenant = "GATEWAY_SENDS_TENANT" // retired-term-ok: deprecated alias, removed in v0.30.0

// SendsTeams reports whether the server says its gateway signs a team claim
// for this app: either name of the setting holds exactly "true".
func SendsTeams() bool {
	return os.Getenv(EnvSendsTeam) == "true" || os.Getenv(EnvSendsTenant) == "true" // retired-term-ok: deprecated alias, removed in v0.30.0
}

// RequireTeams records that the app declares teams, so that the router
// takes the team from the verified assertion's team claim on every gated
// route, and refuses every gated request unless the assertion is enforced.
// ownership.New calls it when app.yaml declares teams, so an app has
// nothing to set by hand, and an app without teams never reads the claim.
func RequireTeams() { teams.Store(true) }

// TeamsRequired reports whether RequireTeams has been called.
func TeamsRequired() bool { return teams.Load() }

// ErrNoTeamKey means TeamKey was asked for a key for an identity with
// no team, or with a value that is not a team identifier. Every such
// identity would share one key, so the caller answers without the cache.
var ErrNoTeamKey = errors.New("gateway: the identity names no team to key the cache by")

// TeamKey returns a key for a cache or any other store kept outside the
// database, prefixed with the identity's team, so that one team's
// entries can never be served to another. Each part is written with its
// length in front of it, so no two lists of parts give the same key, and
// the team, which holds only lower-case letters, digits, hyphens and
// underscores, ends at the first "|".
//
// An identity with no team, or one whose team is not a team
// identifier, answers ErrNoTeamKey rather than a key every such identity
// would share.
func (id Identity) TeamKey(parts ...string) (string, error) {
	id = id.resolved()
	if !ValidTeam(id.Team) {
		return "", ErrNoTeamKey
	}
	var b strings.Builder
	b.WriteString("tenant=")
	b.WriteString(id.Team)
	b.WriteString("|")
	for _, p := range parts {
		b.WriteString(strconv.Itoa(len(p)))
		b.WriteString(":")
		b.WriteString(p)
	}
	return b.String(), nil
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
	return context.WithValue(ctx, ctxKey{}, id.resolved())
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
	for _, h := range []string{HeaderUser, HeaderEmail, HeaderRoles, HeaderGroups, HeaderTenant, HeaderTeam, HeaderAssertion, HeaderReader, "Remote-Name"} {
		DeleteHeader(r.Header, h)
	}
}

// DeleteHeader deletes every value of the header name, under its
// canonical key and under any other spelling of it. A request parsed from
// the wire always uses the canonical key, but code that builds a request
// can set the map directly, under a key Header.Del would miss.
func DeleteHeader(h http.Header, name string) {
	h.Del(name)
	for k := range h {
		if strings.EqualFold(k, name) {
			delete(h, k)
		}
	}
}
