package ownership

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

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

// ErrChildElsewhere means Expire found a record outside the tenant that a
// foreign key ties to one of the tenant's records: a child record stored in
// another tenant or in none, or a row of any table whose key into a
// tenanted table would cascade, or be set to NULL or a default, when the
// tenant's record goes. Expire deletes nothing and names the table.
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

// Tenanted reports whether the policy's app declares tenancy.
func (p *Policy) Tenanted() bool { return p != nil && len(p.tenantTables()) > 0 }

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
	if err := p.foreignRows(ctx, tx, tenant); err != nil {
		return Usage{}, err
	}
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

// querier is what foreignRows needs of a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// foreignRows refuses, with ErrChildElsewhere, when deleting the tenant's
// records would reach a row outside the tenant through a foreign key other
// than a declared child_of link (which Expire checks itself): a key from any
// table, declared or not, that references a tenanted table with ON DELETE
// CASCADE, SET NULL or SET DEFAULT. A row of the tenant's own, in a declared
// tenanted table, is not counted, since Expire deletes it anyway. A key of
// more than one column into a tenanted table is refused whenever it can act,
// since the kit cannot tell which rows it reaches. NO ACTION and RESTRICT
// need nothing: SQLite refuses the delete and the transaction rolls back.
func (p *Policy) foreignRows(ctx context.Context, tx querier, tenant string) error {
	type fk struct {
		from, to, onDelete string
		n                  int
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.name, f.id, f."table", f."from", coalesce(f."to", ''), f.on_delete
		FROM sqlite_schema m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' ORDER BY m.name, f.id, f.seq`)
	if err != nil {
		return err
	}
	type key struct {
		table string
		id    int
	}
	keys := map[key]*fk{}
	targets := map[key]string{}
	var order []key
	for rows.Next() {
		var table, target, from, to, onDelete string
		var id int
		if err := rows.Scan(&table, &id, &target, &from, &to, &onDelete); err != nil {
			rows.Close()
			return err
		}
		k := key{table, id}
		if keys[k] == nil {
			keys[k] = &fk{from: from, to: to, onDelete: strings.ToUpper(onDelete)}
			targets[k] = target
			order = append(order, k)
		}
		keys[k].n++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range order {
		f, target := keys[k], targets[k]
		pt, ok := p.tables[target]
		if !ok || pt.tenant == "" {
			continue
		}
		switch f.onDelete {
		case "CASCADE", "SET NULL", "SET DEFAULT":
		default:
			continue
		}
		// The key names the column it references, or none for the
		// primary key.
		toCol := f.to
		if toCol == "" {
			toCol = pt.id
		}
		ref, declared := p.tables[k.table]
		if declared && ref.parent == pt.name && ref.parentCol == f.from && f.n == 1 && toCol == pt.id {
			continue // the declared child_of link, checked by Expire itself
		}
		if f.n != 1 {
			return fmt.Errorf("%w: %s has a foreign key of %d columns into %s with ON DELETE %s, whose reach the kit cannot check", ErrChildElsewhere, k.table, f.n, pt.name, f.onDelete)
		}
		where := ``
		args := []any{tenant}
		if declared && ref.tenant != "" {
			where = ` AND r.` + q(ref.tenant) + ` IS NOT ?`
			args = append(args, tenant)
		}
		var n int64
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+q(k.table)+` r WHERE r.`+q(f.from)+` IN (SELECT p.`+q(toCol)+` FROM `+q(pt.name)+` p WHERE p.`+q(pt.tenant)+` = ?)`+where, args...).Scan(&n)
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%w: %d in %s, through its foreign key into %s with ON DELETE %s; correct them, then expire again", ErrChildElsewhere, n, k.table, pt.name, f.onDelete)
		}
	}
	return nil
}
