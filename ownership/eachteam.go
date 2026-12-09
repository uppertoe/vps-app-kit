package ownership

import (
	"context"
	"sort"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// EnqueueEachTeam queues one job of the given kind for every team that holds
// a row in any declared table, each with that team verified, so that the
// job's handler acts as that team alone: its context names one team, and
// Check, Visible and every other call that reads the team confine
// themselves to it. It is how work that concerns every team, such as
// statistics or a weekly email, runs: inside one team at a time, and the app
// gets no read that spans teams. A key given with jobs.Key is kept apart for
// each team by the queue. It returns how many jobs it queued.
//
// The team of each job comes from the app's own data, never from the caller:
// the context passed in is used only for cancellation, and its identity,
// verified or not, is not carried into any job.
func (p *Policy) EnqueueEachTeam(ctx context.Context, queue *jobs.Queue, kind string, payload []byte, opts ...jobs.Option) (int, error) {
	if !p.Tenanted() {
		return 0, ErrNotTenanted
	}
	seen := map[string]bool{}
	for _, t := range p.tenantTables() {
		rows, err := p.db.QueryContext(ctx, `SELECT DISTINCT `+q(t.tenant)+` FROM `+q(t.name)+` WHERE `+q(t.tenant)+` IS NOT NULL`)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var team string
			if err := rows.Scan(&team); err != nil {
				rows.Close()
				return 0, err
			}
			if gateway.ValidTenant(team) {
				seen[team] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()
	}
	teams := make([]string, 0, len(seen))
	for team := range seen {
		teams = append(teams, team)
	}
	sort.Strings(teams)
	n := 0
	for _, team := range teams {
		tctx := verified.Mark(gateway.WithIdentity(context.WithoutCancel(ctx), gateway.Identity{Tenant: team}), team)
		_, queued, err := queue.Enqueue(tctx, kind, payload, opts...)
		if err != nil {
			return n, err
		}
		if queued {
			n++
		}
	}
	return n, nil
}
