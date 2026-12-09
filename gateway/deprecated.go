package gateway

// Names from before tenant was renamed team. Each is the new name under its // retired-term-ok: deprecated alias, removed in v0.30.0
// old spelling, and is removed in v0.30.0.

// ErrBadTenant is ErrBadTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use ErrBadTeam. Removed in v0.30.0.
var ErrBadTenant = ErrBadTeam // retired-term-ok: deprecated alias, removed in v0.30.0

// ErrNoTenantKey is ErrNoTeamKey. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use ErrNoTeamKey. Removed in v0.30.0.
var ErrNoTenantKey = ErrNoTeamKey // retired-term-ok: deprecated alias, removed in v0.30.0

// TenantRe is TeamRe. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use TeamRe. Removed in v0.30.0.
var TenantRe = TeamRe // retired-term-ok: deprecated alias, removed in v0.30.0

// ValidTenant is ValidTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use ValidTeam. Removed in v0.30.0.
func ValidTenant(s string) bool { return ValidTeam(s) } // retired-term-ok: deprecated alias, removed in v0.30.0

// RequireTenancy is RequireTeams. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use RequireTeams. Removed in v0.30.0.
func RequireTenancy() { RequireTeams() } // retired-term-ok: deprecated alias, removed in v0.30.0

// TenancyRequired is TeamsRequired. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use TeamsRequired. Removed in v0.30.0.
func TenancyRequired() bool { return TeamsRequired() } // retired-term-ok: deprecated alias, removed in v0.30.0

// TenantKey is TeamKey. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use TeamKey. Removed in v0.30.0.
func (id Identity) TenantKey(parts ...string) (string, error) { return id.TeamKey(parts...) } // retired-term-ok: deprecated alias, removed in v0.30.0

// Tenant is Team. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use Team. Removed in v0.30.0.
func (a Assertion) Tenant() (string, error) { return a.Team() } // retired-term-ok: deprecated alias, removed in v0.30.0

// resolved returns id with Team and its deprecated twin Tenant agreeing. When // retired-term-ok: deprecated alias, removed in v0.30.0
// only one is set, both take its value. When both are set and differ, the
// identity names no team at all, so that it fails closed.
func (id Identity) resolved() Identity {
	switch {
	case id.Tenant == id.Team: // retired-term-ok: deprecated alias, removed in v0.30.0
	case id.Tenant == "": // retired-term-ok: deprecated alias, removed in v0.30.0
		id.Tenant = id.Team // retired-term-ok: deprecated alias, removed in v0.30.0
	case id.Team == "":
		id.Team = id.Tenant // retired-term-ok: deprecated alias, removed in v0.30.0
	default:
		id.Team, id.Tenant = "", "" // retired-term-ok: deprecated alias, removed in v0.30.0
	}
	return id
}
