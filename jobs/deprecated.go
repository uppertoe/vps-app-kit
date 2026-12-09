package jobs

import (
	"context"
	"database/sql"
)

// Names from before tenant was renamed team. Each is the new name under its
// old spelling, and is removed in v0.30.0.

// CancelTenant is CancelTeam.
//
// Deprecated: use CancelTeam. Removed in v0.30.0.
func CancelTenant(db *sql.DB, tenant string) { CancelTeam(db, tenant) }

// ExpireTenant is ExpireTeam.
//
// Deprecated: use ExpireTeam. Removed in v0.30.0.
func (q *Queue) ExpireTenant(ctx context.Context, tenant string) (int64, error) {
	return q.ExpireTeam(ctx, tenant)
}
