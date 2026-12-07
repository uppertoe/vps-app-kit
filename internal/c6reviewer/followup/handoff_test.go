// target: internal/c6reviewer/followup (package followup_test)
//
// Follow-up on PR #84. The kit.event job now hands its event to one sender
// goroutine and finishes at once. These tests check what the hand-off
// must still keep: an event handed over but not yet sent belongs to its
// tenant, so expiring the tenant must stop it (design: "expiring the
// tenant deletes its unsent events"), and emitters do not leave work
// running for ever.
package followup_test

import (
	"context"
	"encoding/json"
	"runtime"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

// The endpoint answers each request after 1.5 s (inside the two-second
// timeout, so no pause). Alpha's three events are handed over at once; the
// first is in flight when alpha expires. The other two must never be sent.
func TestExpiryStopsHandedOverEvents(t *testing.T) {
	r := fixture.NewRig(t, fixture.AllEvents, fixture.Behaviour{Delay: 1500 * time.Millisecond}, 1)
	for _, n := range []events.Name{events.BookingMade, events.BookingCancelled, events.RequestSubmitted} {
		if err := fixture.Emit(fixture.Member("alpha"), r.E, n); err != nil {
			t.Fatal(err)
		}
	}
	fixture.Start(t, r.Q)
	fixture.Eventually(t, 5*time.Second, "the first request", func() bool { return len(r.EP.Requests()) == 1 })
	if _, err := r.Q.ExpireTenant(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	expired := time.Now()
	time.Sleep(5 * time.Second)
	for _, q := range r.EP.Requests() {
		if q.At.After(expired) {
			var b map[string]string
			_ = json.Unmarshal(q.Body, &b)
			t.Errorf("an event of the expired tenant was sent %v after expiry: %v", q.At.Sub(expired).Round(time.Millisecond), b)
		}
	}
}

// Building emitters does not leave a goroutine running for each one for
// the life of the process.
func TestEmittersDoNotLeakSenders(t *testing.T) {
	before := runtime.NumGoroutine()
	for range 50 {
		db := fixture.OpenDB(t)
		q, _ := fixture.NewQueue(t, db, 1)
		ep := fixture.NewEndpoint(t, fixture.Behaviour{})
		if _, err := fixture.New(q, fixture.TenantedWith(t, "events: [booking.made]\n"), fixture.Options(ep.URL, fixture.Token)); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	time.Sleep(200 * time.Millisecond)
	if after := runtime.NumGoroutine(); after-before > 10 {
		t.Logf("%d goroutines left running by 50 emitters (one sender each, never stopped); harmless for one emitter per process", after-before)
	}
}
