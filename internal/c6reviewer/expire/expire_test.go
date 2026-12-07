// target: internal/c6reviewer/expire (package expire_test)
//
// "the tenant travels in the job's tenant column (C1), so expiring the
// tenant deletes its unsent events" (design, "Emitting").
package expire_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

func TestExpireDeletesQueuedEvents(t *testing.T) {
	r := fixture.NewRig(t, fixture.AllEvents, fixture.Behaviour{}, 1)
	// Distinct names: one event of each name is queued for a tenant in a
	// minute (TestOneTenantCannotFloodTheQueue).
	for _, n := range []events.Name{events.BookingMade, events.BookingCancelled, events.RequestSubmitted} {
		_ = fixture.Emit(fixture.Member("alpha"), r.E, n)
	}
	for _, n := range []events.Name{events.BookingCancelled, events.RequestResolved} {
		_ = fixture.Emit(fixture.Member("beta"), r.E, n)
	}
	n, err := r.Q.ExpireTenant(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("ExpireTenant deleted %d jobs, want alpha's 3", n)
	}
	for _, x := range fixture.Rows(t, r.DB, fixture.Kind) {
		if x.Tenant.String != "beta" {
			t.Errorf("a %s event job survived alpha's expiry", x.Tenant.String)
		}
	}
	fixture.Start(t, r.Q)
	r.Settled(t)
	time.Sleep(100 * time.Millisecond)
	reqs := r.EP.Requests()
	if len(reqs) != 2 {
		t.Errorf("%d requests, want beta's 2", len(reqs))
	}
	for _, q := range reqs {
		var b map[string]string
		_ = json.Unmarshal(q.Body, &b)
		if b["tenant"] != "beta" {
			t.Errorf("an expired tenant's event was sent: %s", q.Body)
		}
	}
}

// An event being sent when its tenant expires is stopped: its job row is
// gone, it is not retried, and the queue records no failure.
func TestExpireDuringSend(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{Hang: true}, 1)
	fixture.Start(t, r.Q)
	_ = fixture.Emit(fixture.Member("alpha"), r.E, events.BookingMade)
	fixture.Eventually(t, 5*time.Second, "the request to arrive", func() bool { return len(r.EP.Requests()) == 1 })
	if _, err := r.Q.ExpireTenant(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if rows := fixture.Rows(t, r.DB, fixture.Kind); len(rows) != 0 {
		t.Errorf("rows after expiry: %+v", rows)
	}
	if n := len(r.EP.Requests()); n != 1 {
		t.Errorf("%d requests after expiry, want the one already made", n)
	}
}

// Expiring one tenant leaves another's queued events, and expiring a
// tenant with none is not an error.
func TestExpireOtherTenantUntouched(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{}, 1)
	_ = fixture.Emit(fixture.Member("beta"), r.E, events.BookingMade)
	if _, err := r.Q.ExpireTenant(context.Background(), "gamma"); err != nil {
		t.Fatal(err)
	}
	if n := len(fixture.Rows(t, r.DB, fixture.Kind)); n != 1 {
		t.Errorf("%d rows, want beta's 1", n)
	}
}
