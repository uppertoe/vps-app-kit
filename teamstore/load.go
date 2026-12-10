package teamstore

import (
	"database/sql"

	"github.com/uppertoe/vps-app-kit/sqlitex"
)

// LoadTotals counts work on this store's team databases, including retired
// handles. An open or a rollback still finishing after retirement temporarily
// prevents a complete reading. Close, an unmeasurable open, or exceeding
// OpenMax unfinished retirements makes it unavailable for this store.
func (s *Store) LoadTotals() (sqlitex.LoadTotals, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.opening) != 0 {
		return sqlitex.LoadTotals{}, false
	}
	s.finishRetired()
	if s.loadIncomplete || len(s.finishing) != 0 {
		return sqlitex.LoadTotals{}, false
	}
	total := s.retired
	for _, h := range s.handles {
		t, ok := sqlitex.ReadLoadTotals(h.db)
		if !ok {
			return sqlitex.LoadTotals{}, false
		}
		total.Add(t)
	}
	return total, true
}

// retire moves an idle handle into the historical totals under the same lock
// that removes it from the live set. Closing its file happens outside the lock.
func (s *Store) retire(h *handle) {
	s.account(h.db)
	delete(s.handles, h.team)
}

// account runs under s.mu after the final lease or the end of an attempted
// open. database/sql may still be rolling back a canceled transaction even
// after Tx.Rollback returned ErrTxDone to the caller.
func (s *Store) account(db *sql.DB) {
	if s.closed || s.loadIncomplete {
		return
	}
	if db.Stats().InUse == 0 {
		s.addFinal(db)
		return
	}
	s.finishRetired()
	if len(s.finishing) >= s.o.OpenMax {
		s.loadIncomplete = true
		s.finishing = nil
		return
	}
	s.finishing = append(s.finishing, db)
}

// finishRetired folds completed handles into the totals once. Holding a
// reference for sampling does not delay the normal call to db.Close.
func (s *Store) finishRetired() {
	pending := s.finishing[:0]
	for _, db := range s.finishing {
		if db.Stats().InUse != 0 {
			pending = append(pending, db)
		} else {
			s.addFinal(db)
		}
	}
	clear(s.finishing[len(pending):])
	s.finishing = pending
}

func (s *Store) addFinal(db *sql.DB) {
	t, ok := sqlitex.ReadLoadTotals(db)
	if !ok {
		s.loadIncomplete = true
	}
	s.retired.Add(t)
}

// A successful open can run SQL before a later identity or migration check
// fails. Preserve those counts while the opening is still registered.
func (s *Store) closeUnpublished(db *sql.DB) {
	s.mu.Lock()
	s.account(db)
	s.mu.Unlock()
	_ = db.Close()
}
