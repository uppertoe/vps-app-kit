// Package testkit tests what happens inside an app's pages: which records
// each kind of person may read, change and list. kitgate already proves,
// through the real gateway, who may open each page; testkit drives the
// app's http.Handler in process, so the whole matrix runs in seconds.
//
// The app keeps its access matrix in design-docs/access-matrix.md, a
// Markdown table published with its design docs, which the person who
// owns the app can read and approve. Actions run down the
// side in plain words, each tagged with an id in backticks, and the six
// fixture identities run across. A cell reads yes, no or own: own means
// allowed on the person's own record and refused on anyone else's.
//
// The app's test registers one Action per row id. Run fails when a row has
// no Action or an Action has no row, so the matrix and the tests cannot
// drift apart, and then adds the tampering cases to every action without the
// author writing them: another person's record, a record that does not
// exist (which must answer exactly as another person's record does), forged
// owner fields in the form, the same requests as htmx partials, and a check
// that no response carries a marker from a record its reader may not see.
package testkit

import (
	"context"
	"net/http"
	"strings"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// The six fixture identities, by the key each has in the matrix.
const (
	// Owner is a signed-in person holding the app's ordinary roles.
	Owner = "owner"
	// Peer is another signed-in person with the same roles as Owner.
	Peer = "peer"
	// Admin is a signed-in person who also holds the administrator role.
	Admin = "admin"
	// Anonymous is a visitor who is not signed in. The gateway sends no
	// identity.
	Anonymous = "anonymous"
	// Network is a request the gateway admitted because the organisation's
	// network holds the user role, with nobody signed in.
	Network = "network"
	// Card is a break-glass card's session.
	Card = "card"
	// Outsider is an administrator in another tenant, for an app whose
	// app.yaml declares tenancy. Its column is required then and refused
	// otherwise, and every cell in it reads no: nothing the outsider does
	// reaches a record of the tenant the other identities share.
	Outsider = "outsider"
	// OwnerElsewhere is the Owner's own address and roles in another
	// tenant, for an app whose app.yaml declares tenancy: the same address
	// in another workspace is another account. It has no column; testkit.Run
	// checks it on every row as though its cell read no.
	OwnerElsewhere = "owner-in-another-tenant"
)

// The tenants the fixture identities act in, for an app that declares
// tenancy: every identity that is signed in acts in TenantA, except the
// Outsider, who acts in TenantB.
const (
	TenantA = "tenant-a"
	TenantB = "tenant-b"
)

// Keys lists the identities in the order the matrix's columns take.
var Keys = []string{Owner, Peer, Admin, Anonymous, Network, Card, Outsider}

// Identity is one fixture identity.
type Identity struct {
	// Key is the identity's key in the matrix, such as "owner".
	Key string
	// Email is the address the gateway sends, or "" for an identity that
	// names nobody.
	Email string
	// Roles are the roles the gateway sends.
	Roles []string
	// CardLabel is the break-glass card's label, for Card.
	CardLabel string
	// Tenant is the tenant the gateway names, or "" for none. Seed must
	// store it in the record's tenant column.
	Tenant string
}

// Named reports whether the identity is a signed-in person, who can own
// records.
func (i Identity) Named() bool { return i.Email != "" }

// Sign sets the identity headers the gateway would send, after deleting any
// the request already carries.
func (i Identity) Sign(r *http.Request) {
	gateway.StripHeaders(r)
	switch {
	case i.CardLabel != "":
		r.Header.Set(gateway.HeaderEmail, "breakglass:"+i.CardLabel)
		r.Header.Set(gateway.HeaderUser, "breakglass:"+i.CardLabel)
	case i.Email != "":
		r.Header.Set(gateway.HeaderEmail, i.Email)
		r.Header.Set(gateway.HeaderUser, i.Email)
	}
	if len(i.Roles) > 0 {
		r.Header.Set(gateway.HeaderRoles, strings.Join(i.Roles, ","))
	}
	if i.Tenant != "" {
		r.Header.Set(gateway.HeaderTenant, i.Tenant)
	}
}

// Gateway returns the identity as the router would attach it, for seeding
// records through the app's own store.
func (i Identity) Gateway() gateway.Identity {
	return gateway.Identity{Email: i.Email, Name: i.Email, Card: i.CardLabel, Roles: append([]string(nil), i.Roles...), Tenant: i.Tenant}
}

// Context returns ctx carrying the identity, as a handler would receive it.
func (i Identity) Context(ctx context.Context) context.Context {
	if i.Key == Anonymous {
		return ctx
	}
	return gateway.WithIdentity(ctx, i.Gateway())
}

// Identities builds the six fixture identities. userRoles are the roles
// Owner and Peer hold (default user), adminRole the role Admin holds besides
// them (default admin), and cardRole the one role the card holds (default
// user).
func Identities(userRoles []string, adminRole, cardRole string) map[string]Identity {
	if len(userRoles) == 0 {
		userRoles = []string{gateway.RoleUser}
	}
	if adminRole == "" {
		adminRole = "admin"
	}
	if cardRole == "" {
		cardRole = gateway.RoleUser
	}
	adminRoles := append(append([]string(nil), userRoles...), adminRole)
	return map[string]Identity{
		Owner:     {Key: Owner, Email: "owner@example.org", Roles: append([]string(nil), userRoles...)},
		Peer:      {Key: Peer, Email: "peer@example.org", Roles: append([]string(nil), userRoles...)},
		Admin:     {Key: Admin, Email: "admin@example.org", Roles: adminRoles},
		Anonymous: {Key: Anonymous},
		Network:   {Key: Network, Roles: []string{gateway.RoleUser}},
		Card:      {Key: Card, CardLabel: "Test card", Roles: []string{cardRole}},
	}
}
