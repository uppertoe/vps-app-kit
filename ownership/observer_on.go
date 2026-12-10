//go:build kittest

package ownership

import (
	"context"
	"errors"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/querycapture"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// ObserveTestQueries runs Circuit's test session against the exact stores
// that NewWithStore bound. No database or reader is returned to the caller.
func (p *Policy) ObserveTestQueries(ctx context.Context, s *querycapture.Session) error {
	if !testing.Testing() || p == nil || p.store == nil || s == nil {
		return querycapture.ErrInput
	}
	binding := new(querycapture.Binding)
	binding.Active.Store(s)
	detachApp, err := sqlitex.BindTestQueries(p.db, binding, "")
	if err != nil {
		return err
	}
	defer detachApp()
	if p.db.PingContext(ctx) != nil {
		return querycapture.ErrInput
	}
	detachTeams, err := p.store.ReserveTestObservation(s)
	if err != nil {
		return err
	}
	defer detachTeams()
	defer s.Discard()
	s.Start()
	s.Run()
	if err = s.Freeze(); err != nil {
		return err
	}
	if err = s.Check(ctx, p.db, "", 0); err != nil {
		return err
	}
	for i, team := range s.Teams {
		err := p.store.Read(querycapture.AnalysisContext(s.Contexts[i]), func(r teamstore.Reader) error {
			return s.Check(s.Contexts[i], r, team, i+1)
		})
		if err != nil {
			if errors.Is(err, querycapture.ErrLimit) || errors.Is(err, querycapture.ErrScope) {
				return err
			}
			return querycapture.ErrPlan
		}
	}
	return s.Freeze()
}
