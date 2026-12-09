package jobs

import (
	"context"
	"database/sql"
)

// Names from before tenant was renamed team. Each is the new name under its // retired-term-ok: deprecated alias, removed in v0.30.0
// old spelling, and is removed in v0.30.0.

// CancelTenant is CancelTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use CancelTeam. Removed in v0.30.0.
func CancelTenant(db *sql.DB, tenant string) { CancelTeam(db, tenant) } // retired-term-ok: deprecated alias, removed in v0.30.0

// ExpireTenant is ExpireTeam. // retired-term-ok: deprecated alias, removed in v0.30.0
//
// Deprecated: use ExpireTeam. Removed in v0.30.0.
func (q *Queue) ExpireTenant(ctx context.Context, tenant string) (int64, error) { // retired-term-ok: deprecated alias, removed in v0.30.0
	return q.ExpireTeam(ctx, tenant) // retired-term-ok: deprecated alias, removed in v0.30.0
}
