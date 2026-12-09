package gateway

// Names from before tenant was renamed team. Each is the new name under its
// old spelling, and is removed in v0.30.0.

// ErrBadTenant is ErrBadTeam.
//
// Deprecated: use ErrBadTeam. Removed in v0.30.0.
var ErrBadTenant = ErrBadTeam

// ErrNoTenantKey is ErrNoTeamKey.
//
// Deprecated: use ErrNoTeamKey. Removed in v0.30.0.
var ErrNoTenantKey = ErrNoTeamKey

// TenantRe is TeamRe.
//
// Deprecated: use TeamRe. Removed in v0.30.0.
var TenantRe = TeamRe

// ValidTenant is ValidTeam.
//
// Deprecated: use ValidTeam. Removed in v0.30.0.
func ValidTenant(s string) bool { return ValidTeam(s) }

// RequireTenancy is RequireTeams.
//
// Deprecated: use RequireTeams. Removed in v0.30.0.
func RequireTenancy() { RequireTeams() }

// TenancyRequired is TeamsRequired.
//
// Deprecated: use TeamsRequired. Removed in v0.30.0.
func TenancyRequired() bool { return TeamsRequired() }

// TenantKey is TeamKey.
//
// Deprecated: use TeamKey. Removed in v0.30.0.
func (id Identity) TenantKey(parts ...string) (string, error) { return id.TeamKey(parts...) }

// Tenant is Team.
//
// Deprecated: use Team. Removed in v0.30.0.
func (a Assertion) Tenant() (string, error) { return a.Team() }

// resolved returns id with Team and its deprecated twin Tenant agreeing. When
// only one is set, both take its value. When both are set and differ, the
// identity names no team at all, so that it fails closed.
func (id Identity) resolved() Identity {
	switch {
	case id.Tenant == id.Team:
	case id.Tenant == "":
		id.Tenant = id.Team
	case id.Team == "":
		id.Team = id.Tenant
	default:
		id.Team, id.Tenant = "", ""
	}
	return id
}
