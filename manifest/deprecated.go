package manifest

// Tenancy is Teams.
//
// Deprecated: use Teams. Removed in v0.30.0.
type Tenancy = Teams

// Tenanted is TeamScoped.
//
// Deprecated: use TeamScoped. Removed in v0.30.0.
func (m *Manifest) Tenanted() bool { return m.TeamScoped() }
