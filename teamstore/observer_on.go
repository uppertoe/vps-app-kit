//go:build kittest

package teamstore

import (
	"context"
	"github.com/uppertoe/vps-app-kit/internal/querycapture"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

type queryObserver struct{ binding querycapture.Binding }

func (o *queryObserver) bind(h *handle) error {
	_, err := sqlitex.BindTestQueries(h.db, &o.binding, h.team)
	return err
}
func (o *queryObserver) invalidate(team string) {
	if session := o.binding.Active.Load(); session != nil {
		session.Invalidate(team)
	}
}

// ReserveTestObservation reserves this store's already guarded handles until
// capture and analysis finish. Only Circuit can construct the session.
func (s *Store) ReserveTestObservation(session *querycapture.Session) (func(), error) {
	if s == nil || session == nil {
		return nil, querycapture.ErrInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, querycapture.ErrInput
	}
	if !s.observer.binding.Active.CompareAndSwap(nil, session) {
		return nil, querycapture.ErrBusy
	}
	return func() { s.observer.binding.Active.CompareAndSwap(session, nil) }, nil
}

func analyzingTestQueries(ctx context.Context) bool { return querycapture.IsAnalysis(ctx) }
