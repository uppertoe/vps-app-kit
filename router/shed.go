package router

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/uppertoe/vps-app-kit/secure"
)

// The load-shedding defaults suit an app with one CPU and 256 MiB: enough
// requests at once to keep the CPU and the database busy, a short queue to
// absorb a burst, and a wait short enough that a browser is told to retry
// well before a person gives up on the page. They are a judgement for now:
// the platform's 512 MB benchmark will set the final figures.
const (
	DefaultMaxInFlight = 32
	DefaultMaxQueue    = 64
	DefaultQueueWait   = 500 * time.Millisecond
	DefaultRetryAfter  = 2 * time.Second
)

// BusyMessage is the sentence a 503 from the shedder shows, naming the app
// by its display name (the title in app.yaml), or "This app" when it has
// none.
func BusyMessage(appName string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(appName))
	if name == "" {
		name = "This app"
	}
	return name + " has more requests than it can answer at the moment. Please try again in a few seconds."
}

// busyWriter answers 503 whatever status the app's Busy page writes, so
// that a page which forgets the status cannot turn a refusal into a
// success that a browser or a cache might keep.
type busyWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *busyWriter) WriteHeader(int) {
	if !w.wrote {
		w.wrote = true
		w.ResponseWriter.WriteHeader(http.StatusServiceUnavailable)
	}
}

func (w *busyWriter) Write(b []byte) (int, error) {
	w.WriteHeader(0)
	return w.ResponseWriter.Write(b)
}

func (w *busyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// LoadStats is a snapshot of the shedder, for a status page or a log line.
// It holds counts only, never anything about a request.
type LoadStats struct {
	// InFlight is the number of requests being answered now.
	InFlight int
	// Waiting is the number of requests queued for a free slot.
	Waiting int
	// Shed is the number of requests answered 503 since the app started.
	Shed uint64
	// MaxInFlight and MaxQueue are the limits in force; 0 and 0 when
	// shedding is switched off.
	MaxInFlight, MaxQueue int
}

// shedder bounds the requests the app answers at once. A request takes a
// slot when one is free; otherwise it waits in a short queue for up to
// wait; when the queue is full or the wait runs out it is answered 503 at
// once, which costs the app almost nothing.
type shedder struct {
	slots      chan struct{}
	maxQueue   int64
	wait       time.Duration
	retryAfter string
	waiting    atomic.Int64
	shed       atomic.Uint64
	busy       http.Handler
}

// newShedder returns nil when shedding is switched off (MaxInFlight < 0).
func newShedder(o Options) *shedder {
	if o.MaxInFlight < 0 {
		return nil
	}
	n, q, wait, retry := o.MaxInFlight, o.MaxQueue, o.QueueWait, o.RetryAfter
	if n == 0 {
		n = DefaultMaxInFlight
	}
	switch {
	case q == 0:
		q = DefaultMaxQueue
	case q < 0:
		q = 0
	}
	if wait <= 0 {
		wait = DefaultQueueWait
	}
	if retry <= 0 {
		retry = DefaultRetryAfter
	}
	secs := int((retry + time.Second - 1) / time.Second)
	s := &shedder{
		slots:      make(chan struct{}, n),
		maxQueue:   int64(q),
		wait:       wait,
		retryAfter: strconv.Itoa(secs),
	}
	msg := BusyMessage(o.AppName)
	s.busy = secure.Headers(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Retry-After", s.retryAfter)
		h.Set("Cache-Control", "no-store")
		if o.Busy != nil {
			bw := &busyWriter{ResponseWriter: w}
			o.Busy(bw, r, msg)
			bw.WriteHeader(0)
			return
		}
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(msg + "\n"))
		}
	}))
	return s
}

// acquire takes a slot, waiting in the queue if there is room. It reports
// false when the request must be shed, and also when the client has gone
// away while waiting (gone is then true, and nothing need be written).
func (s *shedder) acquire(ctx context.Context) (ok, gone bool) {
	select {
	case s.slots <- struct{}{}:
		return true, false
	default:
	}
	if s.waiting.Add(1) > s.maxQueue {
		s.waiting.Add(-1)
		return false, false
	}
	defer s.waiting.Add(-1)
	t := time.NewTimer(s.wait)
	defer t.Stop()
	select {
	case s.slots <- struct{}{}:
		return true, false
	case <-t.C:
		return false, false
	case <-ctx.Done():
		return false, true
	}
}

func (s *shedder) release() { <-s.slots }

func (s *shedder) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	ok, gone := s.acquire(r.Context())
	if gone {
		return
	}
	if !ok {
		s.shed.Add(1)
		s.busy.ServeHTTP(w, r)
		return
	}
	defer s.release()
	next.ServeHTTP(w, r)
}

func (s *shedder) stats() LoadStats {
	if s == nil {
		return LoadStats{}
	}
	return LoadStats{
		InFlight:    len(s.slots),
		Waiting:     int(s.waiting.Load()),
		Shed:        s.shed.Load(),
		MaxInFlight: cap(s.slots),
		MaxQueue:    int(s.maxQueue),
	}
}

// Load reports the shedder's counts.
func (rt *Router) Load() LoadStats { return rt.shed.stats() }
