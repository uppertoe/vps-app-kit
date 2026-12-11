package ownership

import (
	"context"
	"errors"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// Usage is how many records one team holds in each team-scoped table, by
// table, and in all of them.
type Usage struct {
	Tables map[string]int64 `json:"tables"`
	Total  int64            `json:"total"`
}

// ErrNotTeamScoped means Usage or Expire was called in an app whose app.yaml
// declares no teams.
var ErrNotTeamScoped = errors.New("ownership: app.yaml declares no teams, so there is no team to count or expire")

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

// TeamScoped reports whether the policy's app declares teams.
func (p *Policy) TeamScoped() bool { return p != nil && p.store != nil }

func (p *Policy) checkTeam(team string) error {
	if !p.TeamScoped() {
		return ErrNotTeamScoped
	}
	if !gateway.ValidTeam(team) {
		return ErrNoTeam
	}
	return nil
}

// Usage counts each declared table in the team's file. An absent file
// contributes zero rows. Only the coordinator's lifecycle handler calls it.
func (p *Policy) Usage(ctx context.Context, team string) (Usage, error) {
	if err := p.checkTeam(team); err != nil {
		return Usage{}, err
	}
	p.expireMu.Lock()
	defer p.expireMu.Unlock()
	return p.filesUsage(ctx, team)
}

// Expire counts the team's records, tombstones the team and removes its
// jobs and folder. The tombstone survives an interrupted removal. The caller
// can retry removal or a failed OnExpire hook.
func (p *Policy) Expire(ctx context.Context, team string) (Usage, error) {
	if err := p.checkTeam(team); err != nil {
		return Usage{}, err
	}
	p.expireMu.Lock()
	defer p.expireMu.Unlock()
	return p.filesExpire(ctx, team)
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
