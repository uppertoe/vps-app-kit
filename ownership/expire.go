package ownership

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// Usage is how many records one tenant holds in each tenanted table, by
// table, and in all of them.
type Usage struct {
	Tables map[string]int64 `json:"tables"`
	Total  int64            `json:"total"`
}

// ErrNotTenanted means Usage or Expire was called in an app whose app.yaml
// declares no tenancy.
var ErrNotTenanted = errors.New("ownership: app.yaml declares no tenancy, so there is no tenant to count or expire")

// ErrChildElsewhere means Expire found a child record stored in another
// tenant, or in none, under one of the tenant's records. Deleting the parent
// would delete it too through ON DELETE CASCADE, or fail for good without
// it, so Expire deletes nothing and names the table.
var ErrChildElsewhere = errors.New("ownership: a child record in another tenant, or in none, belongs to one of the tenant's records")

// OnExpire registers a function that Expire runs, after its transaction
// commits, for a store outside the declared tables, such as a cache keyed
// with TenantKey. The job queue on the policy's database needs no hook:
// Expire deletes its jobs and stops those running. Register each hook at
// start-up. A hook must delete only the tenant's entries and be safe to run
// again. Hooks belong to this policy alone.
func (p *Policy) OnExpire(f func(ctx context.Context, tenant string) error) {
	if p == nil || f == nil {
		return
	}
	p.hookMu.Lock()
	p.hooks = append(p.hooks, f)
	p.hookMu.Unlock()
}

// tenantTables lists the tenanted tables, each child before its parent,
// deepest first, so that deleting in this order never leaves a child whose
// parent has gone.
func (p *Policy) tenantTables() []table {
	depth := func(t table) int {
		d := 0
		for at := t; at.parent != ""; at = p.tables[at.parent] {
			d++
			if d > len(p.tables) {
				break
			}
		}
		return d
	}
	var out []table
	for _, t := range p.tables {
		if t.tenant != "" {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		di, dj := depth(out[i]), depth(out[j])
		if di != dj {
			return di > dj
		}
		return out[i].name < out[j].name
	})
	return out
}

func (p *Policy) checkTenant(tenant string) error {
	if p == nil {
		return errors.New("ownership: the policy is nil; build it with ownership.New")
	}
	if len(p.tenantTables()) == 0 {
		return ErrNotTenanted
	}
	if !gateway.ValidTenant(tenant) {
		return ErrNoTenant
	}
	return nil
}

// Usage counts the tenant's records in every tenanted table that app.yaml
// declares. It never counts a baseline row (whose tenant is NULL) or another
// tenant's. It answers ErrNoTenant for a value that is not a tenant
// identifier, and ErrNotTenanted in an app without tenancy. It does not look
// at who is asking: it is for the coordinator's lifecycle handler (package
// tenancy), never for a page.
func (p *Policy) Usage(ctx context.Context, tenant string) (Usage, error) {
	if err := p.checkTenant(tenant); err != nil {
		return Usage{}, err
	}
	p.expireMu.Lock()
	defer p.expireMu.Unlock()
	u := Usage{Tables: map[string]int64{}}
	for _, t := range p.tenantTables() {
		var n int64
		if err := p.db.QueryRowContext(ctx, `SELECT count(*) FROM `+q(t.name)+` WHERE `+q(t.tenant)+` = ?`, tenant).Scan(&n); err != nil {
			return Usage{}, err
		}
		u.Tables[t.name] = n
		u.Total += n
	}
	return u, nil
}

// Expire deletes the tenant's records from every tenanted table that
// app.yaml declares, in one transaction, children before their parents, and
// returns what it deleted. It never deletes a baseline row or another
// tenant's. A failure deletes nothing. Calling it again for the same tenant
// deletes nothing more and returns zero counts. After the transaction
// commits it runs every hook registered with OnExpire; a hook's error is
// returned, and the call may simply be repeated.
func (p *Policy) Expire(ctx context.Context, tenant string) (Usage, error) {
	if err := p.checkTenant(tenant); err != nil {
		return Usage{}, err
	}
	p.expireMu.Lock()
	defer p.expireMu.Unlock()
	// A running job of the tenant is stopped before and after the delete, so
	// that it cannot write the tenant's records back.
	jobs.CancelTenant(p.db, tenant)
	defer jobs.CancelTenant(p.db, tenant)
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return Usage{}, err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction ignores it
	tables := p.tenantTables()
	for _, t := range tables {
		if t.parent == "" {
			continue
		}
		pt := p.tables[t.parent]
		var n int64
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+q(t.name)+` c JOIN `+q(pt.name)+` p ON p.`+q(pt.id)+` = c.`+q(t.parentCol)+
			` WHERE p.`+q(pt.tenant)+` = ? AND c.`+q(t.tenant)+` IS NOT ?`, tenant, tenant).Scan(&n)
		if err != nil {
			return Usage{}, err
		}
		if n > 0 {
			return Usage{}, fmt.Errorf("%w: %d in %s; correct their tenant column, then expire again", ErrChildElsewhere, n, t.name)
		}
	}
	u := Usage{Tables: map[string]int64{}}
	for _, t := range tables {
		res, err := tx.ExecContext(ctx, `DELETE FROM `+q(t.name)+` WHERE `+q(t.tenant)+` = ?`, tenant)
		if err != nil {
			return Usage{}, fmt.Errorf("ownership: expiring %s: %w", t.name, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return Usage{}, err
		}
		u.Tables[t.name] = n
		u.Total += n
	}
	var hasJobs int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('kit_jobs') WHERE name = 'tenant'`).Scan(&hasJobs); err != nil {
		return Usage{}, err
	}
	if hasJobs == 1 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kit_jobs WHERE tenant = ?`, tenant); err != nil {
			return Usage{}, fmt.Errorf("ownership: expiring the tenant's jobs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Usage{}, err
	}
	p.hookMu.Lock()
	hooks := append([]func(context.Context, string) error(nil), p.hooks...)
	p.hookMu.Unlock()
	// A hook acts for nobody: its context carries the caller's deadline and
	// cancellation, and no identity.
	hctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	var errs []error
	for _, h := range hooks {
		if err := h(hctx, tenant); err != nil {
			errs = append(errs, err)
		}
	}
	return u, errors.Join(errs...)
}
