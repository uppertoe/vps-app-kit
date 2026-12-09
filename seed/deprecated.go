package seed

// Tenant is Team. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use Team. Removed in v0.30.0.
func (p Plan) Tenant(i int) int { return p.Team(i) } // retired-term-ok: deprecated alias, removed in v0.30.0
