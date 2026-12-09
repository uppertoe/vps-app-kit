package manifest

// Tenancy is Teams. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use Teams. Removed in v0.30.0.
type Tenancy = Teams // retired-term-ok: deprecated alias, removed in v0.30.0

// Tenanted is TeamScoped. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use TeamScoped. Removed in v0.30.0.
func (m *Manifest) Tenanted() bool { return m.TeamScoped() } // retired-term-ok: deprecated alias, removed in v0.30.0
