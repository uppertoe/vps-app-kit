package ownership

import (
	"context"
	"errors"
	"sort"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// ErrTeamContext means EnqueueEachTeam was called with a context that
// carries a verified team, which is a request or a job of one team.
var ErrTeamContext = errors.New("ownership: EnqueueEachTeam fans out across teams, so it refuses a context that carries a verified team")

// EnqueueEachTeam queues one job of the given kind for every team that holds
// a row in any declared table, each with that team verified, so that the
// job's handler acts as that team alone: its context names one team, and
// Check, Visible and every other call that reads the team confine
// themselves to it. It is how work that concerns every team, such as
// statistics or a weekly email, runs: inside one team at a time, and the app
// gets no read that spans teams. A key given with jobs.Key is kept apart for
// each team by the queue. It returns how many jobs it queued.
//
// The handler acts as that team and as no person: its context holds no
// address and no role, so the rules private, managed and role refuse inside
// it, and Check and Visible find only public records, records flagged for
// sharing by a read flag, and the baseline. It
// reads and changes the team's other records through an Unrestricted value,
// with ScopeIn, GrantIn and CreateForTeam given Job.Team.
//
// It refuses, with ErrTeamContext, a context that carries a verified team,
// so only scheduled work, or work that names no team, can fan out: a request
// or a job of one team cannot start work in every other. A team that has no
// row in any declared table yet is not known to the app's data, and gets no
// job.
//
// The team of each job comes from the app's own data, never from the caller:
// the context passed in is used only for cancellation, and its identity,
// verified or not, is not carried into any job.
func (p *Policy) EnqueueEachTeam(ctx context.Context, queue *jobs.Queue, kind string, payload []byte, opts ...jobs.Option) (int, error) {
	if !p.TeamScoped() {
		return 0, ErrNotTeamScoped
	}
	if team, _ := verified.Team(ctx); team != "" {
		return 0, ErrTeamContext
	}
	seen := map[string]bool{}
	if p.store != nil {
		// The teams are the folders of the store: a team with a file but no
		// records gets a job, and no file is opened to find it.
		teams, err := p.teamsWithFiles()
		if err != nil {
			return 0, err
		}
		for _, t := range teams {
			seen[t] = true
		}
	}
	for _, t := range p.teamTables() {
		rows, err := p.db.QueryContext(ctx, `SELECT DISTINCT `+q(t.team)+` FROM `+q(t.name)+` WHERE `+q(t.team)+` IS NOT NULL`)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var team string
			if err := rows.Scan(&team); err != nil {
				rows.Close()
				return 0, err
			}
			if gateway.ValidTeam(team) {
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
		tctx := verified.Mark(gateway.WithIdentity(context.WithoutCancel(ctx), gateway.Identity{Team: team}), team)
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
