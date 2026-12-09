// target: internal/c6reviewer/fixture (package fixture)
//
// Rig: a team-scoped app declaring events, its queue and an endpoint, wired
// together the way an app would wire them.
package fixture

import (
	"context"
	"database/sql"
	"testing"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// Rig is one app with events on.
type Rig struct {
	DB       *sql.DB
	Q        *jobs.Queue
	QueueLog *LogBuf
	E        *events.Emitter
	EP       *Endpoint
}

// NewRig builds an app declaring eventsYAML, an endpoint answering as b
// says, and a queue with the given workers, not yet started.
func NewRig(t *testing.T, eventsYAML string, b Behaviour, workers int) *Rig {
	t.Helper()
	db := OpenDB(t)
	q, lb := NewQueue(t, db, workers)
	ep := NewEndpoint(t, b)
	e, err := New(q, TeamScopedWith(t, eventsYAML), Options(ep.URL, Token))
	if err != nil {
		t.Fatalf("events.New refused a valid set-up: %v", err)
	}
	return &Rig{DB: db, Q: q, QueueLog: lb, E: e, EP: ep}
}

// Settled waits until no kit.event job is queued or running.
func (r *Rig) Settled(t *testing.T) []Row {
	t.Helper()
	var rows []Row
	Eventually(t, 15e9, "the event jobs to finish", func() bool {
		rows = Rows(t, r.DB, Kind)
		for _, x := range rows {
			if x.State == "queued" || x.State == "running" {
				return false
			}
		}
		return true
	})
	// The jobs hand their events to the sender; wait for it too.
	if r.E != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15e9)
		defer cancel()
		_ = r.E.Flush(ctx)
	}
	return rows
}
