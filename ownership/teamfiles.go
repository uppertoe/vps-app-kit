package ownership

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// tombstones is the kit's table in the app's own database that records each
// team that Expire has deleted, so that a later claim cannot bring the team's
// file back. The coordinator clears a row through Clear.
const tombstoneTable = "kit_team_tombstone"

// startTombstones makes the table, loads its rows into the store, and removes
// the folder of each tombstoned team, which a restore may have brought back.
func (p *Policy) startTombstones(ctx context.Context) error {
	if _, err := p.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kit_team_stats (team TEXT PRIMARY KEY, rows INTEGER NOT NULL, bytes INTEGER NOT NULL, at TEXT NOT NULL) WITHOUT ROWID`); err != nil {
		return fmt.Errorf("ownership: making kit_team_stats: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kit_team_tombstone (team TEXT PRIMARY KEY, at TEXT NOT NULL) WITHOUT ROWID`); err != nil {
		return fmt.Errorf("ownership: making %s: %w", tombstoneTable, err)
	}
	rows, err := p.db.QueryContext(ctx, `SELECT team FROM `+tombstoneTable)
	if err != nil {
		return err
	}
	var dead []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return err
		}
		if gateway.ValidTeam(t) {
			dead = append(dead, t)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	p.store.SetDead(verified.LifecycleKey, dead)
	// A second process sharing the directory, such as the other release
	// during a deploy overlap, learns of a tombstone written by the first
	// from the table, when a request asks to create the file.
	p.store.SetTombstoneCheck(verified.LifecycleKey, func(ctx context.Context, team string) (bool, error) {
		var n int
		err := p.db.QueryRowContext(ctx, `SELECT count(*) FROM `+tombstoneTable+` WHERE team = ?`, team).Scan(&n)
		return n > 0, err
	})
	for _, t := range dead {
		if err := p.store.Remove(verified.LifecycleKey, ctx, t); err != nil {
			slog.Error("a tombstoned team's folder could not be removed", "team", t, "err", err)
		}
	}
	return nil
}

// fileTables lists the declared tables that live in each team's file.
func (p *Policy) fileTables() []string {
	var out []string
	for name, t := range p.tables {
		if !t.appScope {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func (p *Policy) filesUsage(ctx context.Context, team string) (Usage, error) {
	counts, err := p.store.Count(verified.LifecycleKey, ctx, team, p.fileTables())
	if err != nil {
		return Usage{}, err
	}
	u := Usage{Tables: counts}
	for _, n := range counts {
		u.Total += n
	}
	// The one thing the kit writes about a team into the shared database: how
	// large the team is. The author cannot add to it.
	if size := p.store.Size(verified.LifecycleKey, team); size > 0 {
		if _, err := p.db.ExecContext(ctx, `INSERT INTO kit_team_stats(team, rows, bytes, at) VALUES (?, ?, ?, ?)
			ON CONFLICT(team) DO UPDATE SET rows = excluded.rows, bytes = excluded.bytes, at = excluded.at`,
			team, u.Total, size, time.Now().UTC().Format(time.RFC3339)); err != nil {
			slog.Warn("the team's size could not be recorded", "team", team, "err", err)
		}
	}
	return u, nil
}

// filesExpire deletes a team that keeps its records in a file: it stops the
// team's running jobs, writes the tombstone and deletes the team's jobs in one
// transaction, then removes the team's folder after the requests and jobs
// holding its handle have let go, and runs the hooks. A second call finds the
// tombstone and no folder, and reports zero.
func (p *Policy) filesExpire(ctx context.Context, team string) (Usage, error) {
	u, err := p.filesUsage(ctx, team)
	if err != nil {
		return Usage{}, err
	}
	jobs.CancelTeam(p.db, team)
	defer jobs.CancelTeam(p.db, team)
	if err := p.bury(ctx, team); err != nil {
		return Usage{}, err
	}
	if err := p.store.Remove(verified.LifecycleKey, ctx, team); err != nil {
		return Usage{}, fmt.Errorf("ownership: removing the team's file: %w", err)
	}
	// A request that held the file while the team was removed may have queued
	// a job since the first delete.
	if _, err := p.db.ExecContext(ctx, `DELETE FROM kit_jobs WHERE tenant = ?`, team); err != nil && !strings.Contains(err.Error(), "no such") && !strings.Contains(err.Error(), "no column") {
		return Usage{}, fmt.Errorf("ownership: expiring the team's jobs: %w", err)
	}
	return u, p.runHooks(ctx, team)
}

func (p *Policy) bury(ctx context.Context, team string) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction ignores it
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO `+tombstoneTable+`(team, at) VALUES (?, ?)`, team, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kit_team_stats WHERE team = ?`, team); err != nil {
		return err
	}
	if err := deleteJobs(ctx, tx, team); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteJobs(ctx context.Context, tx *sql.Tx, team string) error {
	var hasJobs int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('kit_jobs') WHERE name = 'tenant'`).Scan(&hasJobs); err != nil {
		return err
	}
	if hasJobs == 1 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM kit_jobs WHERE tenant = ?`, team); err != nil {
			return fmt.Errorf("ownership: expiring the team's jobs: %w", err)
		}
	}
	return nil
}

// Clear removes the team's tombstone, so that its next verified request
// creates a new, empty file. It is for the coordinator's lifecycle handler
// (package teams) and is how an administrator gets a deleted team back.
func (p *Policy) Clear(ctx context.Context, team string) (Usage, error) {
	if p == nil || p.store == nil {
		return Usage{}, ErrNotTeamFiles
	}
	if !gateway.ValidTeam(team) {
		return Usage{}, ErrNoTeam
	}
	p.expireMu.Lock()
	defer p.expireMu.Unlock()
	if _, err := p.db.ExecContext(ctx, `DELETE FROM `+tombstoneTable+` WHERE team = ?`, team); err != nil {
		return Usage{}, err
	}
	p.store.Revive(verified.LifecycleKey, team)
	return Usage{Tables: map[string]int64{}}, nil
}

// teamsWithFiles lists the teams that have a file, for EnqueueEachTeam.
func (p *Policy) teamsWithFiles() ([]string, error) {
	return p.store.Teams()
}
