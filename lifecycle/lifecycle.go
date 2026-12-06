// Package lifecycle tracks where an app is in its life, from starting to
// stopped, so that a deploy can run two versions side by side without both
// doing the work only one should do.
//
//	starting  the process is opening its database and running its checks
//	ready     the checks passed; /readyz answers 200, but no traffic yet
//	active    traffic has arrived, or ActivateAfter has passed; background
//	          work registered with OnActive is running
//	draining  the process has been asked to stop; /readyz answers 503 and
//	          background work has been told to stop
//	stopped   background work has finished
//
// During a blue/green deploy the candidate is ready but not active until
// the proxy sends it traffic, so a candidate that fails its smoke test and
// is removed never started a job. Work that must run in one place at a time
// also takes the singleton lease (package lease), because two versions can
// be active for a few seconds while the old one drains.
//
// The methods fit package serve's options:
//
//	serve.Options{Ready: lc.Ready, OnDrain: lc.Drain, AfterShutdown: lc.Wait,
//		Handler: lc.Track(router)}
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// State is a stage in the app's life.
type State int32

// The stages, in order. A lifecycle only moves forward.
const (
	Starting State = iota
	Ready
	Active
	Draining
	Stopped
)

func (s State) String() string {
	switch s {
	case Starting:
		return "starting"
	case Ready:
		return "ready"
	case Active:
		return "active"
	case Draining:
		return "draining"
	case Stopped:
		return "stopped"
	}
	return fmt.Sprintf("State(%d)", int32(s))
}

// Options configure a Lifecycle.
type Options struct {
	// Log receives each change of state. Default slog.Default().
	Log *slog.Logger
	// ActivateAfter makes a ready app active this long after Started even
	// if no request has arrived, so an app that nobody visits still runs
	// its background work. Default 30 seconds; a negative value means only
	// the first request activates the app.
	ActivateAfter time.Duration
}

type check struct {
	name string
	fn   func(context.Context) error
}

type work struct {
	name string
	fn   func(context.Context) error
}

// Lifecycle is safe for concurrent use. Register checks and work before
// calling Started.
type Lifecycle struct {
	log           *slog.Logger
	activateAfter time.Duration

	mu     sync.Mutex
	state  State
	checks []check
	work   []work
	timer  *time.Timer
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New returns a Lifecycle in the starting state.
func New(o Options) *Lifecycle {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.ActivateAfter == 0 {
		o.ActivateAfter = 30 * time.Second
	}
	return &Lifecycle{log: o.Log, activateAfter: o.ActivateAfter}
}

// State returns the current stage.
func (l *Lifecycle) State() State {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state
}

// Check adds a readiness check, such as pinging the database. Ready runs
// every check on each call. name appears in the log, never in a response.
func (l *Lifecycle) Check(name string, fn func(context.Context) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != Starting {
		panic("lifecycle: Check after Started")
	}
	l.checks = append(l.checks, check{name, fn})
}

// OnActive registers background work to start when the app becomes active.
// fn should run until ctx is done, which happens when the app starts
// draining, and then return promptly. It is started once and not restarted
// if it returns early; an error it returns is logged.
func (l *Lifecycle) OnActive(name string, fn func(context.Context) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != Starting {
		panic("lifecycle: OnActive after Started")
	}
	l.work = append(l.work, work{name, fn})
}

// Started records that start-up has finished and its checks passed: the
// app is ready. Call it after migrations and start-up checks, before
// serving.
func (l *Lifecycle) Started() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != Starting {
		return
	}
	l.set(Ready)
	if l.activateAfter > 0 {
		l.timer = time.AfterFunc(l.activateAfter, func() {
			if l.Activate() {
				l.log.Info("activated without traffic", "after_ms", l.activateAfter.Milliseconds())
			}
		})
	}
}

// Activate makes a ready app active and starts its background work. It
// reports whether this call did so; it does nothing in any other state.
func (l *Lifecycle) Activate() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != Ready {
		return false
	}
	if l.timer != nil {
		l.timer.Stop()
	}
	l.set(Active)
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	for _, w := range l.work {
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			if err := w.fn(ctx); err != nil && !errors.Is(err, context.Canceled) {
				l.log.Error("background work stopped", "work", w.name, "err", err)
			}
		}()
	}
	return true
}

// Ready reports whether the app can serve: it must be ready or active, and
// every check must pass. Pass it to serve.Options.Ready.
func (l *Lifecycle) Ready(ctx context.Context) error {
	l.mu.Lock()
	state, checks := l.state, l.checks
	l.mu.Unlock()
	if state != Ready && state != Active {
		return fmt.Errorf("lifecycle: %s", state)
	}
	for _, c := range checks {
		if err := c.fn(ctx); err != nil {
			return fmt.Errorf("%s: %w", c.name, err)
		}
	}
	return nil
}

// Drain starts the stop: Ready fails from now on and background work is
// told to stop. Pass it to serve.Options.OnDrain.
func (l *Lifecycle) Drain() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state >= Draining {
		return
	}
	if l.timer != nil {
		l.timer.Stop()
	}
	l.set(Draining)
	if l.cancel != nil {
		l.cancel()
	}
}

// Wait drains if that has not happened, waits for background work to
// return, and records the app as stopped. It returns ctx's error if the
// work is still running when ctx ends. Pass it to
// serve.Options.AfterShutdown.
func (l *Lifecycle) Wait(ctx context.Context) error {
	l.Drain()
	done := make(chan struct{})
	go func() {
		l.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return fmt.Errorf("lifecycle: background work still running: %w", ctx.Err())
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != Stopped {
		l.set(Stopped)
	}
	return nil
}

// Track wraps the app's handler so that the first request other than a
// health or readiness probe makes a ready app active. Behind a proxy that
// only routes to a container once the deploy has switched to it, that
// request marks the switch.
func (l *Lifecycle) Track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
			l.mu.Lock()
			ready := l.state == Ready
			l.mu.Unlock()
			if ready && l.Activate() {
				l.log.Info("activated by the first request")
			}
		}
		next.ServeHTTP(w, r)
	})
}

// set changes state and logs it. The caller holds l.mu.
func (l *Lifecycle) set(s State) {
	l.state = s
	l.log.Info("lifecycle", "state", s.String())
}
