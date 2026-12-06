package lifecycle

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestStatesMoveForwardAndReadinessFollowsThem(t *testing.T) {
	ctx := context.Background()
	l := New(Options{Log: quiet(), ActivateAfter: -1})
	var dbDown atomic.Bool
	l.Check("database", func(context.Context) error {
		if dbDown.Load() {
			return errors.New("ping failed")
		}
		return nil
	})
	if l.State() != Starting || l.Ready(ctx) == nil {
		t.Fatal("a starting app must not be ready")
	}
	l.Started()
	if l.State() != Ready || l.Ready(ctx) != nil {
		t.Fatalf("after Started: %s, %v", l.State(), l.Ready(ctx))
	}
	dbDown.Store(true)
	if err := l.Ready(ctx); err == nil || !strings.HasPrefix(err.Error(), "database: ") {
		t.Fatalf("failing check = %v, want it named", err)
	}
	dbDown.Store(false)
	if !l.Activate() || l.State() != Active || l.Ready(ctx) != nil {
		t.Fatalf("after Activate: %s, %v", l.State(), l.Ready(ctx))
	}
	if l.Activate() {
		t.Fatal("Activate twice reported a change")
	}
	l.Drain()
	if l.State() != Draining || l.Ready(ctx) == nil {
		t.Fatalf("a draining app must not be ready: %s", l.State())
	}
	if err := l.Wait(ctx); err != nil || l.State() != Stopped {
		t.Fatalf("Wait: %v, %s", err, l.State())
	}
	// Nothing moves a stopped app backwards.
	l.Started()
	l.Activate()
	if l.State() != Stopped {
		t.Fatalf("stopped app moved to %s", l.State())
	}
}

func TestBackgroundWorkRunsOnlyWhileActive(t *testing.T) {
	l := New(Options{Log: quiet(), ActivateAfter: -1})
	started := make(chan struct{})
	var stoppedCleanly atomic.Bool
	l.OnActive("scheduler", func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		stoppedCleanly.Store(true)
		return ctx.Err()
	})
	l.Started()
	select {
	case <-started:
		t.Fatal("work started while only ready")
	case <-time.After(50 * time.Millisecond):
	}
	l.Activate()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("work did not start when active")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := l.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if !stoppedCleanly.Load() {
		t.Fatal("work was not told to stop")
	}
}

func TestDrainingBeforeActiveStartsNoWork(t *testing.T) {
	l := New(Options{Log: quiet(), ActivateAfter: 20 * time.Millisecond})
	var ran atomic.Bool
	l.OnActive("job", func(context.Context) error { ran.Store(true); return nil })
	l.Started()
	l.Drain() // a candidate removed after a failed smoke test
	time.Sleep(60 * time.Millisecond)
	if l.Activate() || ran.Load() {
		t.Fatal("work started after draining")
	}
}

func TestWaitGivesUpOnWorkThatIgnoresItsContext(t *testing.T) {
	l := New(Options{Log: quiet(), ActivateAfter: -1})
	hold := make(chan struct{})
	defer close(hold)
	l.OnActive("stubborn", func(context.Context) error { <-hold; return nil })
	l.Started()
	l.Activate()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := l.Wait(ctx); err == nil {
		t.Fatal("Wait returned nil with work still running")
	}
	if l.State() != Draining {
		t.Fatalf("state = %s, want draining", l.State())
	}
}

func TestTheFirstRealRequestActivates(t *testing.T) {
	l := New(Options{Log: quiet(), ActivateAfter: -1})
	l.Started()
	h := l.Track(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for _, p := range []string{"/healthz", "/readyz"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
	}
	if l.State() != Ready {
		t.Fatalf("a probe activated the app: %s", l.State())
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if l.State() != Active {
		t.Fatalf("a request did not activate the app: %s", l.State())
	}
}

func TestAnAppNobodyVisitsActivatesAfterTheDelay(t *testing.T) {
	l := New(Options{Log: quiet(), ActivateAfter: 30 * time.Millisecond})
	l.Started()
	deadline := time.Now().Add(2 * time.Second)
	for l.State() != Active && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if l.State() != Active {
		t.Fatalf("state = %s, want active", l.State())
	}
}

func TestRegisteringAfterStartedPanics(t *testing.T) {
	l := New(Options{Log: quiet(), ActivateAfter: -1})
	l.Started()
	for name, f := range map[string]func(){
		"Check":    func() { l.Check("x", func(context.Context) error { return nil }) },
		"OnActive": func() { l.OnActive("x", func(context.Context) error { return nil }) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s after Started did not panic", name)
				}
			}()
			f()
		}()
	}
}
