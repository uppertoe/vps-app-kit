package resources_test

import (
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

// Register's approved noticeboard event carries only a declared resource
// key, or no resource. A visitor's text is never a substitute for a key.
func TestLoanMadeResources(t *testing.T) {
	const declaration = "events: [loan.made]\nresources:\n  buoyancy_aid: a buoyancy aid\n  radio: a radio\n  sail: a sail\n"
	for _, key := range []string{"", "buoyancy_aid", "radio", "sail", "VISITOR-TEXT"} {
		t.Run(key, func(t *testing.T) {
			r := fixture.NewRig(t, declaration, fixture.Behaviour{}, 1)
			if err := fixture.EmitFor(fixture.Member("alpha"), r.E, events.LoanMade, key); err != nil {
				t.Fatal(err)
			}
			fixture.Start(t, r.Q)
			r.Settled(t)
			fixture.Eventually(t, 5*time.Second, "one loan event", func() bool { return len(r.EP.Requests()) == 1 })
			body := strictBody(t, r.EP.Requests()[0].Body)
			wantKey := key
			if key == "VISITOR-TEXT" {
				wantKey = ""
			}
			wantFields := 3
			if wantKey != "" {
				wantFields++
			} else if _, present := body["resource"]; present {
				t.Error("an absent or undeclared resource must be omitted")
			}
			if body["event"] != "loan.made" || body["team"] != "alpha" || body["minute"] == "" || body["resource"] != wantKey || len(body) != wantFields {
				t.Errorf("unexpected loan event: %v", body)
			}
		})
	}
}
