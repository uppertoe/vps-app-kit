// target: internal/c4reviewer/fixture/adapters.go (package fixture)
//
// The one place that names the C4 calls. The design note fixes Usage,
// Expire, OnExpire and tenancy.Handler's shape but leaves some details open:
// what ExpireTenant returns, which fields tenancy.Options has, and how a
// test serves the internal listener. If the implementation differs, change
// only this file.
package fixture

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/tenancy"
)

// TokenEnv is the server setting that holds the Front desk's credential.
const TokenEnv = "KIT_TENANT_TOKEN"

// InternalAddrEnv is the server setting for the internal listener's address.
const InternalAddrEnv = "KIT_INTERNAL_ADDR"

// Usage is (*Policy).Usage as a per-table map and a total.
func Usage(ctx context.Context, p *ownership.Policy, tenant string) (map[string]int64, int64, error) {
	u, err := p.Usage(ctx, tenant)
	return u.Tables, u.Total, err
}

// Expire is (*Policy).Expire as a per-table map and a total.
func Expire(ctx context.Context, p *ownership.Policy, tenant string) (map[string]int64, int64, error) {
	u, err := p.Expire(ctx, tenant)
	return u.Tables, u.Total, err
}

// ExpireJobs is (*jobs.Queue).ExpireTenant. The design says it deletes the
// tenant's queued, running and finished jobs; it does not say what it
// returns besides an error.
func ExpireJobs(ctx context.Context, q *jobs.Queue, tenant string) error {
	_, err := q.ExpireTenant(ctx, tenant)
	return err
}

// Hook is the shape (*ownership.Policy).OnExpire takes.
type Hook = func(ctx context.Context, tenant string) error

// SetHooks registers fns on p. Hooks belong to their policy (finding 2 of
// the design review), and each test builds its own policy, so no clean-up
// is needed.
func SetHooks(_ interface{ Cleanup(func()) }, p *ownership.Policy, fns ...Hook) {
	for _, f := range fns {
		p.OnExpire(f)
	}
}

// RegisterRaw registers fn on p directly.
func RegisterRaw(p *ownership.Policy, fn Hook) { p.OnExpire(fn) }

// WireJobs makes Expire delete q's jobs for the tenant, as the design says
// the app does. The kit now does it by itself (finding 3), and ExpireTenant
// is idempotent, so this does no harm.
func WireJobs(t interface{ Cleanup(func()) }, p *ownership.Policy, q *jobs.Queue, more ...Hook) {
	fns := append([]Hook{func(ctx context.Context, tenant string) error { return ExpireJobs(ctx, q, tenant) }}, more...)
	SetHooks(t, p, fns...)
}

// NewHandler builds the internal handler from KIT_TENANT_TOKEN, as an app
// does. ok is false when no handler was built: the setting is unset, or
// too short.
func NewHandler(p *ownership.Policy, log *slog.Logger) (h http.Handler, ok bool) {
	h, err := tenancy.FromEnv(p, log)
	return h, err == nil && h != nil
}
