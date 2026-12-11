package ownership

import (
	"context"
	"errors"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// ErrTeamContext means EnqueueEachTeam was called with a context that
// carries a verified team, which is a request or a job of one team.
var ErrTeamContext = errors.New("ownership: EnqueueEachTeam fans out across teams, so it refuses a context that carries a verified team")

// EnqueueEachTeam queues one job per existing team file, including empty
// files, and returns how many it queued. Each handler receives a verified
// team with no person or role. Use that context for Store.Read or Store.Tx.
// A job's key is unique within its team. A caller that already carries a
// verified team cannot fan out and receives ErrTeamContext.
func (p *Policy) EnqueueEachTeam(ctx context.Context, queue *jobs.Queue, kind string, payload []byte, opts ...jobs.Option) (int, error) {
	if !p.TeamScoped() {
		return 0, ErrNotTeamScoped
	}
	if team, _ := verified.Team(ctx); team != "" {
		return 0, ErrTeamContext
	}
	teams, err := p.store.Teams()
	if err != nil {
		return 0, err
	}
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
