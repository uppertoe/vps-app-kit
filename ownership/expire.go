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

// Usage is how many records one team holds in each team-scoped table, by
// table, and in all of them.
type Usage struct {
	Tables map[string]int64 `json:"tables"`
	Total  int64            `json:"total"`
}

// ErrNotTeamFiles means Clear was called on a policy whose teams keep their
// records in rows, which leave no tombstone.
var ErrNotTeamFiles = errors.New("ownership: this app keeps its teams' records in rows, so no team has a tombstone to clear")

// ErrNotTeamScoped means Usage or Expire was called in an app whose app.yaml
// declares no teams.
var ErrNotTeamScoped = errors.New("ownership: app.yaml declares no teams, so there is no team to count or expire")

// ErrChildElsewhere means Expire found a record outside the team that a
// foreign key ties to one of the team's records: a child record stored in
// another team or in none, or a row of any table whose key into a
// team-scoped table would cascade, or be set to NULL or a default, when the
// team's record goes. Expire deletes nothing and names the table.
var ErrChildElsewhere = errors.New("ownership: a child record in another team, or in none, belongs to one of the team's records")

// OnExpire registers a function that Expire runs, after its transaction
// commits, for a store outside the declared tables, such as a cache keyed
// with TeamKey. The job queue on the policy's database needs no hook:
// Expire deletes its jobs and stops those running. Register each hook at
// start-up. A hook must delete only the team's entries and be safe to run
// again. Hooks belong to this policy alone.
func (p *Policy) OnExpire(f func(ctx context.Context, team string) error) {
	if p == nil || f == nil {
		return
	}
	p.hookMu.Lock()
	p.hooks = append(p.hooks, f)
	p.hookMu.Unlock()
}

// teamTables lists the team-scoped tables, each child before its parent,
// deepest first, so that deleting in this order never leaves a child whose
// parent has gone.
func (p *Policy) teamTables() []table {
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
		if t.team != "" {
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

// TeamScoped reports whether the policy's app declares teams.
func (p *Policy) TeamScoped() bool { return p != nil && (p.store != nil || len(p.teamTables()) > 0) }

func (p *Policy) checkTeam(team string) error {
	if p == nil {
		return errors.New("ownership: the policy is nil; build it with ownership.New")
	}
	if p.store != nil {
		if !gateway.ValidTeam(team) {
			return ErrNoTeam
		}
		return nil
	}
	if len(p.teamTables()) == 0 {
		return ErrNotTeamScoped
	}
	if !gateway.ValidTeam(team) {
		return ErrNoTeam
	}
	return nil
}

// Usage counts the team's records in every team-scoped table that app.yaml
// declares. It never counts a baseline row (whose team is NULL) or another
// team's. It answers ErrNoTeam for a value that is not a team
// identifier, and ErrNotTeamScoped in an app without teams. It does not look
// at who is asking: it is for the coordinator's lifecycle handler (package
// teams), never for a page.
func (p *Policy) Usage(ctx context.Context, team string) (Usage, error) {
	if err := p.checkTeam(team); err != nil {
		return Usage{}, err
	}
	p.expireMu.Lock()
	defer p.expireMu.Unlock()
	if p.store != nil {
		return p.filesUsage(ctx, team)
	}
	u := Usage{Tables: map[string]int64{}}
	for _, t := range p.teamTables() {
		var n int64
		if err := p.db.QueryRowContext(ctx, `SELECT count(*) FROM `+q(t.name)+` WHERE `+q(t.team)+` = ?`, team).Scan(&n); err != nil {
			return Usage{}, err
		}
		u.Tables[t.name] = n
		u.Total += n
	}
	return u, nil
}

// Expire deletes the team's records from every team-scoped table that
// app.yaml declares, in one transaction, children before their parents, and
// returns what it deleted. It never deletes a baseline row or another
// team's. A failure deletes nothing. Calling it again for the same team
// deletes nothing more and returns zero counts. After the transaction
// commits it runs every hook registered with OnExpire; a hook's error is
// returned, and the call may simply be repeated.
func (p *Policy) Expire(ctx context.Context, team string) (Usage, error) {
	if err := p.checkTeam(team); err != nil {
		return Usage{}, err
	}
	p.expireMu.Lock()
	defer p.expireMu.Unlock()
	if p.store != nil {
		return p.filesExpire(ctx, team)
	}
	// A running job of the team is stopped before and after the delete, so
	// that it cannot write the team's records back.
	jobs.CancelTeam(p.db, team)
	defer jobs.CancelTeam(p.db, team)
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return Usage{}, err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction ignores it
	tables := p.teamTables()
	if err := p.foreignRows(ctx, tx, team); err != nil {
		return Usage{}, err
	}
	for _, t := range tables {
		if t.parent == "" {
			continue
		}
		pt := p.tables[t.parent]
		var n int64
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+q(t.name)+` c JOIN `+q(pt.name)+` p ON p.`+q(pt.id)+` = c.`+q(t.parentCol)+
			` WHERE p.`+q(pt.team)+` = ? AND c.`+q(t.team)+` IS NOT ?`, team, team).Scan(&n)
		if err != nil {
			return Usage{}, err
		}
		if n > 0 {
			return Usage{}, fmt.Errorf("%w: %d in %s; correct their team column, then expire again", ErrChildElsewhere, n, t.name)
		}
	}
	u := Usage{Tables: map[string]int64{}}
	for _, t := range tables {
		res, err := tx.ExecContext(ctx, `DELETE FROM `+q(t.name)+` WHERE `+q(t.team)+` = ?`, team)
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
		if _, err := tx.ExecContext(ctx, `DELETE FROM kit_jobs WHERE tenant = ?`, team); err != nil {
			return Usage{}, fmt.Errorf("ownership: expiring the team's jobs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return Usage{}, err
	}
	return u, p.runHooks(ctx, team)
}

// runHooks runs the hooks registered with OnExpire, each for nobody.
func (p *Policy) runHooks(ctx context.Context, team string) error {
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
		if err := h(hctx, team); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// querier is what foreignRows needs of a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// foreignRows refuses, with ErrChildElsewhere, when deleting the team's
// records would reach a row outside the team through a foreign key other
// than a declared child_of link (which Expire checks itself): a key from any
// table, declared or not, that references a team-scoped table with ON DELETE
// CASCADE, SET NULL or SET DEFAULT. A row of the team's own, in a declared
// team-scoped table, is not counted, since Expire deletes it anyway. A key of
// more than one column into a team-scoped table is refused whenever it can act,
// since the kit cannot tell which rows it reaches. NO ACTION and RESTRICT
// need nothing: SQLite refuses the delete and the transaction rolls back.
func (p *Policy) foreignRows(ctx context.Context, tx querier, team string) error {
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
		if !ok || pt.team == "" {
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
		args := []any{team}
		if declared && ref.team != "" {
			where = ` AND r.` + q(ref.team) + ` IS NOT ?`
			args = append(args, team)
		}
		var n int64
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+q(k.table)+` r WHERE r.`+q(f.from)+` IN (SELECT p.`+q(toCol)+` FROM `+q(pt.name)+` p WHERE p.`+q(pt.team)+` = ?)`+where, args...).Scan(&n)
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%w: %d in %s, through its foreign key into %s with ON DELETE %s; correct them, then expire again", ErrChildElsewhere, n, k.table, pt.name, f.onDelete)
		}
	}
	return nil
}
