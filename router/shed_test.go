package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
)

// blocking registers GET /slow, which counts the requests inside it, keeps
// the highest count, and returns when release is closed.
func blocking(rt *Router, release <-chan struct{}) (inside, most *atomic.Int64) {
	inside, most = new(atomic.Int64), new(atomic.Int64)
	rt.HandleFunc("GET /slow", access.Public("load test"), func(w http.ResponseWriter, r *http.Request) {
		n := inside.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		<-release
		inside.Add(-1)
		_, _ = w.Write([]byte("done"))
	})
	return inside, most
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestShedUnderLoad fires many slow requests at once. No more than
// MaxInFlight run together, MaxQueue wait, every other request is answered
// 503 with Retry-After without waiting, /healthz still answers, and the
// queued requests complete once slots free.
func TestShedUnderLoad(t *testing.T) {
	const inFlight, queue, total = 4, 4, 60
	rt := New(Options{PublicOrigin: origin, MaxInFlight: inFlight, MaxQueue: queue, QueueWait: 10 * time.Second, RetryAfter: 1500 * time.Millisecond})
	release := make(chan struct{})
	_, most := blocking(rt, release)

	type result struct {
		code  int
		retry string
		took  time.Duration
	}
	results := make(chan result, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			w := httptest.NewRecorder()
			rt.ServeHTTP(w, httptest.NewRequest("GET", "/slow", nil))
			results <- result{w.Code, w.Header().Get("Retry-After"), time.Since(start)}
		}()
	}
	waitFor(t, "the slots and queue to fill", func() bool {
		s := rt.Load()
		return s.InFlight == inFlight && s.Waiting == queue && s.Shed == total-inFlight-queue
	})

	// Saturated: the health check is never shed.
	hw := httptest.NewRecorder()
	rt.ServeHTTP(hw, httptest.NewRequest("GET", "/healthz", nil))
	if hw.Code != 200 {
		t.Fatalf("/healthz answered %d while the app was saturated", hw.Code)
	}

	// The shed requests have already been answered, quickly.
	shed := 0
	for shed < total-inFlight-queue {
		r := <-results
		if r.code != http.StatusServiceUnavailable {
			t.Fatalf("a request finished with %d before any slot was released", r.code)
		}
		if r.retry != "2" {
			t.Fatalf("Retry-After %q, want 2 (1.5 s rounded up)", r.retry)
		}
		if r.took > 2*time.Second {
			t.Fatalf("a shed request took %v; it must be answered at once", r.took)
		}
		shed++
	}

	close(release)
	wg.Wait()
	close(results)
	ok := 0
	for r := range results {
		if r.code != 200 {
			t.Fatalf("a queued or running request answered %d", r.code)
		}
		ok++
	}
	if ok != inFlight+queue {
		t.Fatalf("%d requests completed, want %d", ok, inFlight+queue)
	}
	if m := most.Load(); m > inFlight {
		t.Fatalf("%d requests ran at once, above the bound of %d", m, inFlight)
	}
	if s := rt.Load(); s.InFlight != 0 || s.Waiting != 0 || s.Shed != total-inFlight-queue {
		t.Fatalf("after the burst: %+v", s)
	}
}

func TestShedQueueWaitRunsOut(t *testing.T) {
	rt := New(Options{PublicOrigin: origin, MaxInFlight: 1, QueueWait: 50 * time.Millisecond})
	release := make(chan struct{})
	defer close(release)
	inside, _ := blocking(rt, release)
	go rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil))
	waitFor(t, "the slot to fill", func() bool { return inside.Load() == 1 })

	start := time.Now()
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest("GET", "/slow", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503 once the wait ran out", w.Code)
	}
	if took := time.Since(start); took < 50*time.Millisecond || took > 5*time.Second {
		t.Fatalf("a queued request was answered after %v; want about the queue wait", took)
	}
	h := w.Header()
	for k, want := range map[string]string{"Retry-After": "2", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"} {
		if got := h.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	if h.Get("Content-Security-Policy") == "" {
		t.Error("the 503 lacks the kit's security headers")
	}
}

func TestShedNoQueue(t *testing.T) {
	rt := New(Options{PublicOrigin: origin, MaxInFlight: 1, MaxQueue: -1, QueueWait: 10 * time.Second})
	release := make(chan struct{})
	defer close(release)
	inside, _ := blocking(rt, release)
	go rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil))
	waitFor(t, "the slot to fill", func() bool { return inside.Load() == 1 })
	start := time.Now()
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest("GET", "/slow", nil))
	if w.Code != http.StatusServiceUnavailable || time.Since(start) > 2*time.Second {
		t.Fatalf("with no queue a busy app must answer 503 at once; got %d after %v", w.Code, time.Since(start))
	}
}

func TestShedClientGoneWhileQueued(t *testing.T) {
	rt := New(Options{PublicOrigin: origin, MaxInFlight: 1, QueueWait: 10 * time.Second})
	release := make(chan struct{})
	defer close(release)
	inside, _ := blocking(rt, release)
	go rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil))
	waitFor(t, "the slot to fill", func() bool { return inside.Load() == 1 })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil).WithContext(ctx))
		close(done)
	}()
	waitFor(t, "the request to queue", func() bool { return rt.Load().Waiting == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a queued request whose client went away kept waiting")
	}
	if s := rt.Load(); s.Waiting != 0 || s.Shed != 0 {
		t.Fatalf("a request whose client went away is neither queued nor counted as shed: %+v", s)
	}
}

func TestShedOff(t *testing.T) {
	rt := New(Options{PublicOrigin: origin, MaxInFlight: -1})
	release := make(chan struct{})
	inside, _ := blocking(rt, release)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil))
		}()
	}
	waitFor(t, "every request to run", func() bool { return inside.Load() == 50 })
	close(release)
	wg.Wait()
	if s := rt.Load(); s != (LoadStats{}) {
		t.Fatalf("with shedding off the stats are empty, got %+v", s)
	}
}

func TestShedDefaults(t *testing.T) {
	s := New(Options{PublicOrigin: origin}).Load()
	if s.MaxInFlight != DefaultMaxInFlight || s.MaxQueue != DefaultMaxQueue {
		t.Fatalf("defaults: %+v", s)
	}
}

// busyAnswer fills the one slot and returns the answer to a second request,
// which has no queue to wait in.
func busyAnswer(t *testing.T, o Options) *httptest.ResponseRecorder {
	t.Helper()
	o.PublicOrigin, o.MaxInFlight, o.MaxQueue = origin, 1, -1
	rt := New(o)
	release := make(chan struct{})
	inside, _ := blocking(rt, release)
	done := make(chan struct{})
	go func() {
		rt.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/slow", nil))
		close(done)
	}()
	waitFor(t, "the slot to fill", func() bool { return inside.Load() == 1 })
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, httptest.NewRequest("GET", "/slow", nil))
	close(release)
	<-done
	return w
}

func TestBusyMessageNamesTheApp(t *testing.T) {
	w := busyAnswer(t, Options{AppName: "Recipe box"})
	want := "Recipe box has more requests than it can answer at the moment. Please try again in a few seconds.\n"
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != want {
		t.Fatalf("got %d %q, want 503 %q", w.Code, w.Body.String(), want)
	}
	if got := BusyMessage("  "); got != "This app has more requests than it can answer at the moment. Please try again in a few seconds." {
		t.Fatalf("a missing name reads %q", got)
	}
	if got := BusyMessage("Bad\r\nSet-Cookie: x"); got[:len("BadSet-Cookie: x has")] != "BadSet-Cookie: x has" {
		t.Fatalf("control characters were kept: %q", got)
	}
}

// The app's own busy page gets the sentence, and the answer stays a 503
// with Retry-After and no-store even when the page writes another status.
func TestBusyPage(t *testing.T) {
	var got string
	w := busyAnswer(t, Options{AppName: "Suggestion box", Busy: func(w http.ResponseWriter, r *http.Request, msg string) {
		got = msg
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<p>" + msg + "</p>"))
	}})
	if !strings.HasPrefix(got, "Suggestion box has more requests") {
		t.Fatalf("the page was given %q", got)
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("the busy page's 200 got through: %d", w.Code)
	}
	if w.Header().Get("Retry-After") != "2" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("headers: %v", w.Header())
	}
	if !strings.Contains(w.Body.String(), "Suggestion box") {
		t.Fatalf("body %q", w.Body.String())
	}
	// A page that writes nothing still answers 503.
	w = busyAnswer(t, Options{Busy: func(http.ResponseWriter, *http.Request, string) {}})
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("an empty busy page answered %d", w.Code)
	}
}
