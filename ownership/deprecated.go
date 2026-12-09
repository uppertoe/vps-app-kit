//lint:file-ignore SA1019 the old name of the setting is read, and tested, until v0.30.0

package ownership

import "github.com/uppertoe/vps-app-kit/gateway"

// Names from before tenant was renamed team. Each is the new name under its // retired-term-ok: deprecated alias, removed in v0.30.0
// old spelling, and is removed in v0.30.0.

// SettingTenant is the server setting's name before the rename, which is still read. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use SettingTeam. Removed in v0.30.0.
const SettingTenant = gateway.EnvSendsTenant // retired-term-ok: deprecated alias, removed in v0.30.0

// ErrNoTenant is ErrNoTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use ErrNoTeam. Removed in v0.30.0.
var ErrNoTenant = ErrNoTeam // retired-term-ok: deprecated alias, removed in v0.30.0

// ErrNotTenanted is ErrNotTeamScoped. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use ErrNotTeamScoped. Removed in v0.30.0.
var ErrNotTenanted = ErrNotTeamScoped // retired-term-ok: deprecated alias, removed in v0.30.0

// Tenanted is TeamScoped. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use TeamScoped. Removed in v0.30.0.
func (p *Policy) Tenanted() bool { return p.TeamScoped() } // retired-term-ok: deprecated alias, removed in v0.30.0

// Tenant is Team. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use Team. Removed in v0.30.0.
func (g Grant) Tenant(tableName string) (string, error) { return g.Team(tableName) } // retired-term-ok: deprecated alias, removed in v0.30.0

// CreateForTenant is CreateForTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use CreateForTeam. Removed in v0.30.0.
func (e Everyone) CreateForTenant(owner, tenant string) Grant { return e.CreateForTeam(owner, tenant) } // retired-term-ok: deprecated alias, removed in v0.30.0

// CreateUnderForTenant is CreateUnderForTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use CreateUnderForTeam. Removed in v0.30.0.
func (e Everyone) CreateUnderForTenant(parentKey any, owner, tenant string) Grant { // retired-term-ok: deprecated alias, removed in v0.30.0
	return e.CreateUnderForTeam(parentKey, owner, tenant) // retired-term-ok: deprecated alias, removed in v0.30.0
}
