package ownership

// Names from before tenant was renamed team. Each is the new name under its
// old spelling, and is removed in v0.30.0.

// SettingTenant is SettingTeam.
//
// Deprecated: use SettingTeam. Removed in v0.30.0.
const SettingTenant = SettingTeam

// ErrNoTenant is ErrNoTeam.
//
// Deprecated: use ErrNoTeam. Removed in v0.30.0.
var ErrNoTenant = ErrNoTeam

// ErrNotTenanted is ErrNotTeamScoped.
//
// Deprecated: use ErrNotTeamScoped. Removed in v0.30.0.
var ErrNotTenanted = ErrNotTeamScoped

// Tenanted is TeamScoped.
//
// Deprecated: use TeamScoped. Removed in v0.30.0.
func (p *Policy) Tenanted() bool { return p.TeamScoped() }

// Tenant is Team.
//
// Deprecated: use Team. Removed in v0.30.0.
func (g Grant) Tenant(tableName string) (string, error) { return g.Team(tableName) }

// CreateForTenant is CreateForTeam.
//
// Deprecated: use CreateForTeam. Removed in v0.30.0.
func (e Everyone) CreateForTenant(owner, tenant string) Grant { return e.CreateForTeam(owner, tenant) }

// CreateUnderForTenant is CreateUnderForTeam.
//
// Deprecated: use CreateUnderForTeam. Removed in v0.30.0.
func (e Everyone) CreateUnderForTenant(parentKey any, owner, tenant string) Grant {
	return e.CreateUnderForTeam(parentKey, owner, tenant)
}
