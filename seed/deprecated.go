package seed

// Tenant is Team.
//
// Deprecated: use Team. Removed in v0.30.0.
func (p Plan) Tenant(i int) int { return p.Team(i) }
