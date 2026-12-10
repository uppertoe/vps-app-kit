package teamstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

// ErrTombstoned means the team has been deleted, and no file is created or
// opened for it until the coordinator clears the tombstone.
var ErrTombstoned = errors.New("teamstore: the team has been removed, and its file is not created or opened again")

// The operations below take a team identifier, so each needs the key from
// internal/verified, which only the kit's own packages can name: the
// coordinator's lifecycle handler reaches them through package ownership, and
// an app cannot call them with a team of its choice.

// SetDead replaces the set of tombstoned teams. ownership.NewWithStore calls
// it with the tombstones it read from the app's database, and removes the
// directory of each, so that a restore cannot bring a deleted team back.
func (s *Store) SetDead(_ verified.Lifecycle, teams []string) {
	s.mu.Lock()
	s.dead = map[string]bool{}
	for _, t := range teams {
		s.dead[t] = true
		s.observer.invalidate(t)
	}
	s.broadcast()
	s.mu.Unlock()
}

// SetTombstoneCheck gives the store a way to ask the shared database whether a
// team has a tombstone, which Ensure does before it creates a file, since
// another process may have deleted the team since this one loaded the set.
func (s *Store) SetTombstoneCheck(_ verified.Lifecycle, f func(ctx context.Context, team string) (bool, error)) {
	s.mu.Lock()
	s.tombstoned = f
	s.mu.Unlock()
}

// Revive removes the team's tombstone in memory, so that the router may create
// its file again.
func (s *Store) Revive(_ verified.Lifecycle, team string) {
	s.mu.Lock()
	delete(s.dead, team)
	s.broadcast()
	s.mu.Unlock()
}

// Count counts the rows of each named table in the team's file, and reports
// zero for each when the team has no file or has been removed.
func (s *Store) Count(_ verified.Lifecycle, ctx context.Context, team string, tables []string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, t := range tables {
		out[t] = 0
	}
	if !gateway.ValidTeam(team) {
		return nil, ErrNoTeam
	}
	err := s.Read(verified.Mark(ctx, team), func(r Reader) error {
		for _, t := range tables {
			var n int64
			if err := r.QueryRowContext(ctx, `SELECT count(*) FROM "`+t+`"`).Scan(&n); err != nil {
				return fmt.Errorf("teamstore: counting %s: %w", t, err)
			}
			out[t] = n
		}
		return nil
	})
	if errors.Is(err, ErrNoFile) || errors.Is(err, ErrTombstoned) {
		return out, nil
	}
	return out, err
}

// Size is the size in bytes of the team's file, or zero when it has none.
func (s *Store) Size(_ verified.Lifecycle, team string) int64 {
	if !gateway.ValidTeam(team) {
		return 0
	}
	st, err := os.Lstat(filepath.Join(s.dir, team, fileName))
	if err != nil || !st.Mode().IsRegular() {
		return 0
	}
	return st.Size()
}

// Remove buries the team, waits for the requests and jobs that hold its
// handle to let go, closes the handle and deletes the team's folder with the
// file and its WAL. From the moment it starts, every call for the team gets
// ErrTombstoned. It is idempotent: a team with no folder is a success.
func (s *Store) Remove(_ verified.Lifecycle, ctx context.Context, team string) error {
	if !gateway.ValidTeam(team) {
		return ErrNoTeam
	}
	s.mu.Lock()
	if s.dead == nil {
		s.dead = map[string]bool{}
	}
	s.dead[team] = true
	s.observer.invalidate(team)
	s.broadcast()
	for {
		h, opening := s.handles[team], s.opening[team]
		if opening == nil && (h == nil || h.idle()) {
			if h != nil {
				s.retire(h)
			}
			s.mu.Unlock()
			if h != nil {
				_ = h.db.Close()
			}
			break
		}
		wait := s.changed
		if opening != nil {
			wait = opening.done
		}
		s.mu.Unlock()
		select {
		case <-wait:
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
		s.mu.Lock()
	}
	folder := filepath.Join(s.dir, team)
	if st, err := os.Lstat(folder); err == nil && !st.IsDir() {
		return fmt.Errorf("%w: %s", ErrNotRegular, folder)
	}
	return os.RemoveAll(folder)
}
