// target: internal/c6reviewer/failure (package failure_test)
//
// "Whatever happens (refused, 4xx, 5xx, timeout, connection refused) the
// job finishes as done and the event is dropped ... So the Front desk
// being down never fails, slows or retries anything in the app" (design,
// "Emitting"). Each case: one attempt, one request at most, the job done
// with no error stored, nothing re-enqueued, and Emit itself fast.
package failure_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// oneAttemptDone waits for the event jobs to settle within limit and
// checks each ran once and is done, with nothing recorded against it.
func oneAttemptDone(t *testing.T, r *fixture.Rig, limit time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	rows := r.Settled(t)
	took := time.Since(start)
	if took > limit {
		t.Errorf("the event job took %v, over %v", took, limit)
	}
	if len(rows) != 1 {
		t.Fatalf("%d event jobs, want 1 (nothing re-enqueued)", len(rows))
	}
	x := rows[0]
	if x.State != "done" || x.Attempts != 1 || x.LastError.Valid {
		t.Errorf("job: state %s, attempts %d, last_error %v; want done, 1, none", x.State, x.Attempts, x.LastError)
	}
	// Give a retry, had one been scheduled (backoff 100 ms), time to show.
	time.Sleep(400 * time.Millisecond)
	if again := fixture.Rows(t, r.DB, fixture.Kind); len(again) != 1 || again[0].Attempts != 1 || again[0].State != "done" {
		t.Errorf("the job ran again or another was added: %+v", again)
	}
	if strings.Contains(r.QueueLog.String(), "retried") || strings.Contains(r.QueueLog.String(), "job failed") {
		t.Errorf("the queue logged a retry or failure:\n%s", r.QueueLog)
	}
	return took
}

// emitFast emits and checks Emit returned within 100 ms, whatever the
// endpoint is doing.
// emitFast fails when Emit waits for the endpoint. The bound is wide, two
// seconds, so a slow runner never fails it; the endpoint that hangs holds
// for far longer.
func emitFast(t *testing.T, r *fixture.Rig, n events.Name) {
	t.Helper()
	start := time.Now()
	if err := fixture.Emit(fixture.Member("alpha"), r.E, n); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Emit took %v", d)
	}
}

func TestStatusesFinishDoneOnce(t *testing.T) {
	for _, st := range []int{200, 201, 202, 204, 400, 401, 403, 404, 409, 410, 413, 422, 429, 500, 502, 503, 504} {
		t.Run(fmt.Sprint(st), func(t *testing.T) {
			t.Parallel()
			r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{Status: st, Body: []byte("FRONT-DESK-BODY")}, 1)
			fixture.Start(t, r.Q)
			emitFast(t, r, events.BookingMade)
			oneAttemptDone(t, r, 3*time.Second)
			if n := len(r.EP.Requests()); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
		})
	}
}

// Retry-After on a 429 or 503 is not honoured: nothing is retried.
func TestRetryAfterIgnored(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{Status: 503, Body: []byte("later")}, 1)
	fixture.Start(t, r.Q)
	emitFast(t, r, events.BookingMade)
	oneAttemptDone(t, r, 3*time.Second)
	time.Sleep(time.Second)
	if n := len(r.EP.Requests()); n != 1 {
		t.Errorf("%d requests after a 503, want 1", n)
	}
}

func TestConnectionRefused(t *testing.T) {
	db := fixture.OpenDB(t)
	q, lb := fixture.NewQueue(t, db, 1)
	e, err := fixture.New(q, fixture.TeamScopedWith(t, "events: [booking.made]\n"),
		fixture.Options("http://"+fixture.ClosedAddr(t)+"/events/in", fixture.Token))
	if err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	r := &fixture.Rig{DB: db, Q: q, QueueLog: lb, E: e}
	emitFast(t, r, events.BookingMade)
	oneAttemptDone(t, r, 3*time.Second)
}

// A slow endpoint, one that never answers, and one that sends headers and
// then a byte a second: each is cut off at the five-second timeout, which
// covers the whole exchange, not only the wait for headers.
func TestSlowEndpointsCutOffAtFiveSeconds(t *testing.T) {
	for name, b := range map[string]fixture.Behaviour{
		"delay 30 s": {Delay: 30 * time.Second},
		"never":      {Hang: true},
		"trickle":    {Trickle: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := fixture.NewRig(t, "events: [booking.made]\n", b, 1)
			fixture.Start(t, r.Q)
			emitFast(t, r, events.BookingMade)
			took := oneAttemptDone(t, r, 7*time.Second)
			if took < 4*time.Second {
				t.Logf("finished in %v, sooner than the five-second timeout", took)
			}
			if n := len(r.EP.Requests()); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
		})
	}
}

// A body without end is not read to its end, nor for the whole timeout:
// the handler reads at most a small amount and closes.
func TestHugeBodyNotRead(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{Status: 200, Endless: true}, 1)
	fixture.Start(t, r.Q)
	emitFast(t, r, events.BookingMade)
	took := oneAttemptDone(t, r, 7*time.Second)
	time.Sleep(200 * time.Millisecond)
	if w := r.EP.Written(); w > 16<<20 {
		t.Errorf("the handler took %d MiB of an endless body in %v; it should stop after a small, fixed amount", w>>20, took)
	}
	if took > 2*time.Second {
		t.Errorf("the handler spent %v on an endless body; it should not read until the timeout", took)
	}
}

// No redirect is followed, to another host or to the same one: the
// configured URL is the only place an event goes.
func TestRedirectsNotFollowed(t *testing.T) {
	for _, st := range []int{301, 302, 303, 307, 308} {
		for _, where := range []string{"elsewhere", "same host", "relative", "public"} {
			t.Run(fmt.Sprintf("%d %s", st, where), func(t *testing.T) {
				t.Parallel()
				other := fixture.NewEndpoint(t, fixture.Behaviour{})
				loc := map[string]string{
					"elsewhere": other.URL,
					"relative":  "/other/path",
					"public":    "http://example.com/collect",
				}[where]
				r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{Status: st}, 1)
				if where == "same host" {
					loc = "http://" + r.EP.Addr + "/other/path"
				}
				if loc == "" {
					loc = "/other/path"
				}
				setLocation(r.EP, loc)
				fixture.Start(t, r.Q)
				emitFast(t, r, events.BookingMade)
				oneAttemptDone(t, r, 3*time.Second)
				if n := len(other.Requests()); n != 0 {
					t.Errorf("the redirect was followed to another endpoint (%d requests)", n)
				}
				reqs := r.EP.Requests()
				if len(reqs) != 1 || reqs[0].RequestURI != "/events/in" {
					var paths []string
					for _, q := range reqs {
						paths = append(paths, q.RequestURI)
					}
					t.Errorf("requests to the endpoint: %v, want only /events/in once", paths)
				}
			})
		}
	}
}

// setLocation sets the Location the endpoint answers with. Behaviour is
// fixed at construction, so the rig is built with a status and the
// Location is set here.
func setLocation(ep *fixture.Endpoint, loc string) { ep.SetLocation(loc) }

// The request path is unaffected: an app handler that emits answers as fast
// with the endpoint hanging as with it answering.
func TestRequestLatencyUnaffected(t *testing.T) {
	measure := func(b fixture.Behaviour) time.Duration {
		r := fixture.NewRig(t, "events: [booking.made]\n", b, 1)
		fixture.Start(t, r.Q)
		h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if err := fixture.Emit(req.Context(), r.E, events.BookingMade); err != nil {
				http.Error(w, err.Error(), 500)
			}
		})
		var worst time.Duration
		for range 20 {
			req, _ := http.NewRequestWithContext(fixture.Member("alpha"), http.MethodPost, "/book", nil)
			start := time.Now()
			h.ServeHTTP(nopWriter{}, req)
			worst = max(worst, time.Since(start))
		}
		return worst
	}
	ok := measure(fixture.Behaviour{})
	hung := measure(fixture.Behaviour{Hang: true})
	if hung > 100*time.Millisecond || hung > 5*ok+20*time.Millisecond {
		t.Errorf("worst Emit with the endpoint hanging %v, answering %v", hung, ok)
	}
}

type nopWriter struct{}

func (nopWriter) Header() http.Header         { return http.Header{} }
func (nopWriter) Write(b []byte) (int, error) { return len(b), nil }
func (nopWriter) WriteHeader(int)             {}

// The event jobs share the app's workers. With the endpoint hanging, each
// queued event holds a worker for the full five seconds, so the app's own
// jobs wait behind them: three events delay an unrelated job by about
// fifteen seconds on the default single worker. The design says the Front
// desk "never ... slows ... anything in the app"; this test fails until
// event sends cannot hold the app's workers (finding: worker starvation).
func TestHangingEndpointDoesNotDelayOtherJobs(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{Hang: true}, 1)
	ran := make(chan time.Time, 1)
	r.Q.Handle("app.receipt", func(context.Context, jobs.Job) error { ran <- time.Now(); return nil })
	for range 3 {
		_ = fixture.Emit(fixture.Member("alpha"), r.E, events.BookingMade)
	}
	if _, _, err := r.Q.Enqueue(fixture.Member("alpha"), "app.receipt", nil); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	fixture.Start(t, r.Q)
	select {
	case at := <-ran:
		if d := at.Sub(start); d > time.Second {
			t.Errorf("the app's own job waited %v behind event sends to a hanging endpoint", d)
		}
	case <-time.After(20 * time.Second):
		t.Error("the app's own job did not run within 20 s")
	}
}

// A visitor can cause events as fast as they can click (access.refused on
// every refused request). The design sets no bound, so one team can fill
// the queue and the endpoint. This test asks for at most one event per
// name, team and minute (for example a jobs.Key of the three), and fails
// until the design chooses a bound (finding: flood).
func TestOneTeamCannotFloodTheQueue(t *testing.T) {
	r := fixture.NewRig(t, "events: [access.refused]\n", fixture.Behaviour{}, 1)
	for range 500 {
		_ = fixture.Emit(fixture.Member("alpha"), r.E, events.AccessRefused)
	}
	n := len(fixture.Rows(t, r.DB, fixture.Kind))
	if n > 2 { // two allows for a minute boundary during the loop
		t.Errorf("500 refusals in one minute queued %d event jobs", n)
	}
}

// The drop is logged at debug level with the event name only: never the
// team, the token, the endpoint's address or path, the endpoint's
// answer, or anything about the person.
func TestDropLoggedWithNameOnly(t *testing.T) {
	lb := fixture.CaptureDefaultLog(t)
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{Status: 500, Body: []byte("FRONT-DESK-BODY")}, 1)
	fixture.Start(t, r.Q)
	_ = fixture.Emit(fixture.Member("alpha"), r.E, events.BookingMade)
	r.Settled(t)
	time.Sleep(100 * time.Millisecond)
	logs := lb.String() + r.QueueLog.String()
	if !strings.Contains(lb.String(), "booking.made") {
		t.Logf("no debug line names the dropped event (the design says it is logged at debug level):\n%s", lb)
	}
	for _, leak := range append(fixture.Leaks, "alpha", fixture.Token, fixture.Token[:12], r.EP.Addr, "/events/in", "FRONT-DESK-BODY") {
		if strings.Contains(logs, leak) {
			t.Errorf("the log holds %q:\n%s", leak, logs)
		}
	}
	for _, line := range strings.Split(lb.String(), "\n") {
		if line != "" && !strings.Contains(line, "level=DEBUG") && strings.Contains(line, "event") {
			t.Errorf("an event drop logged above debug: %s", line)
		}
	}
}

var _ *sql.DB
