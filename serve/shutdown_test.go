package serve

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/release"
	"github.com/uppertoe/vps-app-kit/router"
)

// syncBuf is a log sink the server goroutines can write to safely.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type running struct {
	base string
	done chan error
	stop context.CancelFunc
	log  *syncBuf
}

func start(t *testing.T, o Options) *running {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuf{}
	o.Listener = ln
	if o.DrainDelay == 0 {
		o.DrainDelay = -1 // none
	}
	o.Log = slog.New(slog.NewJSONHandler(logs, nil))
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{base: "http://" + ln.Addr().String(), done: make(chan error, 1), stop: cancel, log: logs}
	go func() { r.done <- RunWith(ctx, o) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(15 * time.Second):
			t.Error("server did not stop")
		}
	})
	return r
}

func get(t *testing.T, url string) (int, string, http.Header) {
	t.Helper()
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return 0, err.Error(), nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestReadyzReflectsTheCheckAndSaysNothingMore(t *testing.T) {
	var fail atomic.Bool
	r := start(t, Options{
		Handler: http.NotFoundHandler(),
		Ready: func(context.Context) error {
			if fail.Load() {
				return errors.New("database at /data/app.db unreachable")
			}
			return nil
		},
	})
	code, body, h := get(t, r.base+"/readyz")
	if code != 200 || body != "ready\n" {
		t.Fatalf("ready: %d %q", code, body)
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", h.Get("Cache-Control"))
	}
	if h.Get(release.Header) != release.Current() {
		t.Errorf("X-Release = %q, want %q", h.Get(release.Header), release.Current())
	}
	fail.Store(true)
	for i := 0; i < 3; i++ {
		code, body, _ = get(t, r.base+"/readyz")
		if code != 503 || body != "not ready\n" {
			t.Fatalf("not ready: %d %q", code, body)
		}
	}
	// The reason is logged once, on the change, and never sent to the client.
	if n := strings.Count(r.log.String(), "database at /data/app.db unreachable"); n != 1 {
		t.Errorf("reason logged %d times, want 1: %s", n, r.log.String())
	}
	resp, err := http.Post(r.base+"/readyz", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /readyz = %d", resp.StatusCode)
	}
}

func TestReadyzTimesOutASlowCheck(t *testing.T) {
	r := start(t, Options{
		Handler: http.NotFoundHandler(),
		Ready: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})
	began := time.Now()
	code, _, _ := get(t, r.base+"/readyz")
	if code != 503 {
		t.Fatalf("slow check: %d", code)
	}
	if d := time.Since(began); d > readyTimeout+time.Second {
		t.Fatalf("slow check took %v", d)
	}
}

func TestReadyzIsAnsweredBeforeTheAppsRouter(t *testing.T) {
	// A router that refuses everything, as a gated app does to a request
	// with no identity, still lets the probe through.
	deny := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnauthorized) })
	r := start(t, Options{Handler: deny})
	if code, _, _ := get(t, r.base+"/readyz"); code != 200 {
		t.Fatalf("readyz behind a denying router: %d", code)
	}
	code, _, h := get(t, r.base+"/anything")
	if code != 401 || h.Get(release.Header) == "" {
		t.Fatalf("app route: %d, X-Release %q", code, h.Get(release.Header))
	}
}

func TestShutdownTurnsUnreadyFirstAndFinishesInFlightRequests(t *testing.T) {
	entered := make(chan struct{})
	unblock := make(chan struct{})
	var drained atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-unblock
		_, _ = w.Write([]byte("finished"))
	})
	r := start(t, Options{
		Handler:         mux,
		DrainDelay:      300 * time.Millisecond,
		ShutdownTimeout: 5 * time.Second,
		OnDrain:         func() { drained.Store(true) },
	})

	type result struct {
		code int
		body string
	}
	slow := make(chan result, 1)
	go func() {
		code, body, _ := get(t, r.base+"/slow")
		slow <- result{code, body}
	}()
	<-entered
	r.stop() // as SIGTERM would

	// During the drain delay the server still answers, but is unready.
	deadline := time.Now().Add(250 * time.Millisecond)
	for !drained.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !drained.Load() {
		t.Fatal("OnDrain was not called")
	}
	if code, _, _ := get(t, r.base+"/readyz"); code != 503 {
		t.Fatalf("readyz while draining = %d, want 503", code)
	}

	// The request that was running when shutdown began completes.
	time.Sleep(400 * time.Millisecond) // past the drain delay: the listener is closed
	close(unblock)
	res := <-slow
	if res.code != 200 || res.body != "finished" {
		t.Fatalf("in-flight request: %d %q", res.code, res.body)
	}
	if err := <-r.done; err != nil {
		t.Fatalf("RunWith: %v", err)
	}
	r.done <- nil // for the cleanup
	// New connections are refused once the server has stopped.
	if code, _, _ := get(t, r.base+"/readyz"); code != 0 {
		t.Fatalf("server still answering after shutdown: %d", code)
	}
}

func TestShutdownDeadlineCutsOffAStuckRequest(t *testing.T) {
	entered := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stuck", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	})
	var after atomic.Bool
	r := start(t, Options{
		Handler:         mux,
		DrainDelay:      time.Millisecond,
		ShutdownTimeout: 200 * time.Millisecond,
		AfterShutdown:   func(context.Context) error { after.Store(true); return nil },
	})
	go get(t, r.base+"/stuck")
	<-entered
	began := time.Now()
	r.stop()
	err := <-r.done
	r.done <- err
	if err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Fatalf("RunWith = %v, want the deadline error", err)
	}
	if d := time.Since(began); d > 3*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
	if !after.Load() {
		t.Error("AfterShutdown did not run")
	}
}

func TestConcurrentProbesRunOneCheckAtATime(t *testing.T) {
	var inFlight, most atomic.Int32
	r := start(t, Options{
		Handler: http.NotFoundHandler(),
		Ready: func(context.Context) error {
			n := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
			return nil
		},
	})
	get(t, r.base+"/readyz") // one answer to fall back on
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, _, _ := get(t, r.base+"/readyz"); code != 200 {
				t.Errorf("probe = %d", code)
			}
		}()
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Fatalf("%d checks ran at once, want 1", most.Load())
	}
}

// The router sheds load beyond its limit with a fast 503. Neither probe may
// be shed: /healthz is exempt in the router, and /readyz is answered before
// the router is reached.
func TestProbesAreNeverShed(t *testing.T) {
	entered := make(chan struct{})
	unblock := make(chan struct{})
	defer close(unblock)
	rt := router.New(router.Options{PublicOrigin: "https://app.example.org",
		MaxInFlight: 1, MaxQueue: -1, QueueWait: 10 * time.Millisecond})
	rt.HandleFunc("GET /slow", access.Public("test"), func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-unblock
	})
	r := start(t, Options{Handler: rt})
	go get(t, r.base+"/slow")
	<-entered // the only slot is taken

	if code, _, _ := get(t, r.base+"/slow"); code != http.StatusServiceUnavailable {
		t.Fatalf("a request beyond the limit = %d, want 503", code)
	}
	for _, p := range []string{"/healthz", "/readyz"} {
		if code, _, _ := get(t, r.base+p); code != http.StatusOK {
			t.Errorf("%s while the app is full = %d, want 200", p, code)
		}
	}
}
