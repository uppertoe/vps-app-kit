// target: internal/c5reviewer/queue (package queue_test)
//
// jobs.Ephemeral and jobs.Permanent on their own, with an ordinary handler,
// so a fault in the queue is not hidden behind the mail transport.
package queue_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/jobs"
)

func TestEphemeralWipesOnDoneAndOnFailure(t *testing.T) {
	for _, outcome := range []string{"done", "failed-permanent", "failed-exhausted", "panic"} {
		t.Run(outcome, func(t *testing.T) {
			db := fixture.OpenDB(t)
			q, lb := fixture.NewQueue(t, db, 2)
			q.Handle("secretive", func(ctx context.Context, j jobs.Job) error {
				err := fmt.Errorf("smtp: 550 <%s> %s", persona, subject)
				switch outcome {
				case "done":
					return nil
				case "failed-permanent":
					return fixture.Permanent(err)
				case "panic":
					panic(err.Error())
				}
				return err
			})
			payload := []byte(`{"to":"` + persona + `","text":"` + text + `"}`)
			if _, _, err := q.Enqueue(fixture.InTenant("ws-a"), "secretive", payload, fixture.Ephemeral()); err != nil {
				t.Fatal(err)
			}
			fixture.Start(t, q)
			want := "failed"
			if outcome == "done" {
				want = "done"
			}
			fixture.Eventually(t, want, func() bool { r := fixture.Rows(t, db, ""); return len(r) == 1 && r[0].State == want })
			r := fixture.Rows(t, db, "")[0]
			if len(r.Payload) != 0 {
				t.Errorf("payload %q kept", r.Payload)
			}
			noMarkers(t, "last_error", r.LastError.String)
			noMarkers(t, "the queue's log", lb.String())
			if outcome == "failed-permanent" && r.Attempts != 1 {
				t.Errorf("a permanent error was tried %d times", r.Attempts)
			}
		})
	}
}

// Permanent is recognised through wrapping, and Permanent(nil) is not an
// error at all (so a handler written "return jobs.Permanent(err)" after a
// nil check is not needed to stay correct).
func TestPermanentWrapping(t *testing.T) {
	base := errors.New("bad recipient")
	p := fixture.Permanent(base)
	if !errors.Is(p, base) {
		t.Errorf("Permanent(err) does not wrap err")
	}
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 5)
	q.Handle("wrapped", func(ctx context.Context, j jobs.Job) error { return fmt.Errorf("handler: %w", p) })
	q.Handle("nilperm", func(ctx context.Context, j jobs.Job) error { return fixture.Permanent(nil) })
	if _, _, err := q.Enqueue(context.Background(), "wrapped", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := q.Enqueue(context.Background(), "nilperm", nil); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "both finished", func() bool {
		n := 0
		for _, r := range fixture.Rows(t, db, "") {
			if r.State == "done" || r.State == "failed" {
				n++
			}
		}
		return n == 2
	})
	for _, r := range fixture.Rows(t, db, "") {
		switch r.Kind {
		case "wrapped":
			if r.State != "failed" || r.Attempts != 1 {
				t.Errorf("wrapped Permanent: %s after %d attempts", r.State, r.Attempts)
			}
		case "nilperm":
			if r.State != "done" {
				t.Errorf("Permanent(nil) left the job %s", r.State)
			}
		}
	}
}

// Once an ephemeral job is done, no column of kit_jobs holds any of its
// payload.
func TestEphemeralLeavesNothingInAnyColumn(t *testing.T) {
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 2)
	q.Handle("secretive", func(ctx context.Context, j jobs.Job) error { return nil })
	if _, _, err := q.Enqueue(fixture.InTenant("ws-a"), "secretive", []byte(text), fixture.Ephemeral()); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	fixture.Eventually(t, "done", func() bool { r := fixture.Rows(t, db, ""); return len(r) == 1 && r[0].State == "done" })
	noMarkers(t, "kit_jobs", fixture.RawDump(t, db))
}
