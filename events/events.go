// Package events emits noticeboard events: that something happened in a
// tenant, such as a booking, and nothing more. The club's noticeboard turns
// the tenant into a short tag with a keyed hash, so other visitors see that
// the club is in use without seeing anything a visitor typed.
//
// An event carries its name, from a fixed vocabulary that no app can extend
// or construct from text, its tenant, and the minute. It is sent through the
// job queue, once, to an endpoint on the server's internal network, and is
// dropped if the endpoint does not take it, so the noticeboard's
// availability never fails, slows or retries anything in the app.
package events

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/manifest"
)

// Name is one event of the vocabulary. Its field is unexported, so an app
// can only use the values below; there is no way to make a Name from text.
type Name struct{ s string }

// String is the event's wire name.
func (n Name) String() string { return n.s }

// The vocabulary. These are variables only so that they can be named in
// code; reassigning one cannot widen the vocabulary, since every check reads
// the manifest's own list (manifest.KnownEvent).
var (
	BookingMade      = Name{"booking.made"}
	BookingCancelled = Name{"booking.cancelled"}
	RequestSubmitted = Name{"request.submitted"}
	RequestResolved  = Name{"request.resolved"}
	AccessRefused    = Name{"access.refused"}
)

// JobKind is the job kind New registers.
const JobKind = "kit.event"

// Settings read by FromEnv.
const (
	EnvURL   = "EVENTS_URL"
	EnvToken = "EVENTS_TOKEN"
)

// MinToken is the shortest token accepted, in bytes.
const MinToken = 32

// The sender's limits: one attempt, a short timeout, and a pause after a
// failure during which events are dropped at once, so a Front desk that is
// down holds the app's workers for at most one timeout in each pause.
const (
	sendTimeout = 2 * time.Second
	pauseAfter  = 30 * time.Second
	// A queued event whose minute is further than this from the clock is
	// dropped.
	minuteSlack = time.Hour
)

// Options configure an Emitter. Both URL and Token empty means events are
// off.
type Options struct {
	URL   string
	Token string
	// Log receives one debug line for each dropped event, naming only the
	// event. Default slog.Default().
	Log *slog.Logger
	// Dial, if set, replaces the network dialler, for tests. The address it
	// connects to must still be private.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
}

// FromEnv reads and checks EVENTS_URL and EVENTS_TOKEN.
func FromEnv() (Options, error) {
	o := Options{URL: os.Getenv(EnvURL), Token: os.Getenv(EnvToken)}
	return o, o.check()
}

var serviceRe = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

func privateAddr(a netip.Addr) bool {
	if !a.IsValid() || a.Is4In6() || a.Zone() != "" {
		return false
	}
	for _, p := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "fc00::/7", "::1/128"} {
		if netip.MustParsePrefix(p).Contains(a) {
			return true
		}
	}
	return false
}

// check refuses settings that are not both empty or both valid. It never
// repeats the token.
func (o Options) check() error {
	switch {
	case o.URL == "" && o.Token == "":
		return nil
	case o.URL == "" || o.Token == "":
		return fmt.Errorf("events: set both %s and %s, or neither", EnvURL, EnvToken)
	case len(o.Token) < MinToken || strings.IndexFunc(o.Token, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0:
		return fmt.Errorf("events: %s must hold at least %d printable ASCII characters and no white space", EnvToken, MinToken)
	}
	return checkURL(o.URL)
}

// checkURL accepts only http://<service name or private IP>:<port>/<path>.
func checkURL(raw string) error {
	bad := fmt.Errorf("events: %s must be http://<service>:<port>/<path>, with no user, query or fragment", EnvURL)
	if strings.IndexFunc(raw, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 || strings.ContainsAny(raw, "?#\\@") {
		return bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Path == "" || u.Path == "/" {
		return bad
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return bad
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return bad
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !privateAddr(ip) {
			return fmt.Errorf("events: %s must name a private address", EnvURL)
		}
	} else if !serviceRe.MatchString(strings.ToLower(host)) || strings.Contains(u.Host, "[") {
		return fmt.Errorf("events: %s must name a single Docker service", EnvURL)
	}
	return nil
}

// Emitter emits the app's declared events. One with events off emits
// nothing.
type Emitter struct {
	// resources are the declared resource keys, copied at New, so a change
	// to the manifest afterwards adds none.
	resources map[string]bool
	q         *jobs.Queue
	o         Options
	declared  map[string]bool
	client    *http.Client

	mu          sync.Mutex
	pausedUntil time.Time
	// out feeds the one sender goroutine. A job only hands its event over,
	// so it never holds one of the app's workers while the endpoint is slow;
	// with the buffer full an event is dropped.
	out chan jobs.Job
	// expired holds the tenants expired since their events were handed
	// over, with when, so the sender drops their events; inflight cancels
	// a post under way for an expired tenant.
	expired    map[string]time.Time
	inflight   string
	cancelPost context.CancelFunc
	busy       int // events handed over and not yet sent or dropped
	stopWatch  func()
	closeOnce  sync.Once
	closed     bool
	done       chan struct{}
}

// outBuffer is how many events may wait for the sender.
const outBuffer = 256

// New checks the options and the manifest's events, and, with events on,
// registers the kit.event job on q. With both URL and Token empty, events
// are off: Emit refuses an undeclared event and otherwise does nothing, and
// no job kind is registered.
func New(q *jobs.Queue, m *manifest.Manifest, o Options) (*Emitter, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if err := o.check(); err != nil {
		return nil, err
	}
	e := &Emitter{o: o, declared: map[string]bool{}, resources: map[string]bool{}}
	if m != nil {
		if err := m.CheckEvents(); err != nil {
			return nil, err
		}
		for _, n := range m.Events {
			e.declared[n] = true
		}
		for k := range m.Resources {
			if m.ResourceKey(k) {
				e.resources[k] = true
			}
		}
	}
	if o.URL == "" || len(e.declared) == 0 {
		return e, nil
	}
	if q == nil {
		return nil, errors.New("events: New needs the job queue")
	}
	e.q = q
	e.out = make(chan jobs.Job, outBuffer)
	e.expired = map[string]time.Time{}
	e.done = make(chan struct{})
	// Expiring a tenant (ownership.Expire, jobs.ExpireTenant) cancels its
	// jobs; the events it has handed over are dropped too, and a post under
	// way is cancelled.
	e.stopWatch = q.WatchCancel(func(tenant string) {
		e.mu.Lock()
		e.expired[tenant] = time.Now()
		for t, at := range e.expired {
			if time.Since(at) > minuteSlack {
				delete(e.expired, t)
			}
		}
		if e.inflight == tenant && e.cancelPost != nil {
			e.cancelPost()
		}
		e.mu.Unlock()
	})
	go func() {
		defer close(e.done)
		for j := range e.out {
			ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
			e.mu.Lock()
			_, gone := e.expired[j.Tenant]
			e.inflight, e.cancelPost = j.Tenant, cancel
			e.mu.Unlock()
			if !gone {
				e.post(ctx, j)
			}
			e.mu.Lock()
			e.inflight, e.cancelPost = "", nil
			e.busy--
			e.mu.Unlock()
			cancel()
		}
	}()
	dial := o.Dial
	if dial == nil {
		d := net.Dialer{Timeout: sendTimeout}
		dial = d.DialContext
	}
	e.client = &http.Client{
		Timeout:       sendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				c, err := dial(ctx, network, address)
				if err != nil {
					return nil, err
				}
				// The name resolved; the address connected to must still be
				// private, or nothing is written.
				ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
				if err != nil || !privateAddr(ap.Addr()) {
					c.Close()
					return nil, errors.New("events: the endpoint's address is not private")
				}
				return c, nil
			},
			MaxResponseHeaderBytes: 4 << 10,
		},
	}
	q.Handle(JobKind, e.send)
	return e, nil
}

// ErrUndeclared means Emit was given an event the app's app.yaml does not
// declare under events, or the zero Name.
var ErrUndeclared = errors.New("events: the event is not declared under events in app.yaml")

const minuteLayout = "2006-01-02T15:04Z"

var minuteRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}Z$`)

// Emit queues the event for the tenant of the person in ctx, at the current
// minute. It refuses an undeclared event even with events off. With events
// off, or no valid tenant, it does nothing. One event of each name is queued
// for a tenant in a minute; more are dropped.
func (e *Emitter) Emit(ctx context.Context, n Name) error { return e.EmitForTx(ctx, nil, n, "") }

// EmitTx is Emit inside tx, so that the event is queued only if the write
// that calls for it commits. A nil tx is Emit.
func (e *Emitter) EmitTx(ctx context.Context, tx *sql.Tx, n Name) error {
	return e.EmitForTx(ctx, tx, n, "")
}

// EmitFor is Emit naming a resource by its key, one of app.yaml's
// resources. A key that is not declared, including "" and any text a
// visitor typed, names no resource: the event is sent without one. Only the
// key travels; the noticeboard holds the words.
func (e *Emitter) EmitFor(ctx context.Context, n Name, key string) error {
	return e.EmitForTx(ctx, nil, n, key)
}

// EmitForTx is EmitFor inside tx.
func (e *Emitter) EmitForTx(ctx context.Context, tx *sql.Tx, n Name, key string) error {
	if e == nil || n.s == "" || !e.declared[n.s] || !manifest.KnownEvent(n.s) {
		return ErrUndeclared
	}
	if e.q == nil {
		return nil
	}
	// The event belongs to the team the router verified, not to whatever
	// tenant an identity built by the caller names.
	team, _ := verified.Team(ctx)
	if !gateway.ValidTenant(team) {
		return nil
	}
	id := gateway.Identity{Tenant: team}
	minute := time.Now().UTC().Truncate(time.Minute).Format(minuteLayout)
	if _, ok := e.resources[key]; !ok {
		key = ""
	}
	b, _ := json.Marshal(struct {
		Event    string `json:"event"`
		Minute   string `json:"minute"`
		Resource string `json:"resource,omitempty"`
	}{n.s, minute, key})
	// The queue takes the tenant from the identity, and keeps it in its own
	// column; nothing else of the person goes with the job.
	jctx := verified.Mark(gateway.WithIdentity(context.WithoutCancel(ctx), id), team)
	opts := []jobs.Option{jobs.Ephemeral(), jobs.MaxAttempts(1), jobs.Key("kit.event|" + n.s + "|" + key + "|" + minute)}
	var err error
	if tx != nil {
		_, _, err = e.q.EnqueueTx(jctx, tx, JobKind, b, opts...)
	} else {
		_, _, err = e.q.Enqueue(jctx, JobKind, b, opts...)
	}
	return err
}

// payloadOK checks a queued payload again, since any code with the queue
// can enqueue a kit.event job: exactly the keys event and minute, and
// resource when it names a declared resource, a declared event of the
// vocabulary, and a minute near the clock.
func (e *Emitter) payloadOK(raw []byte) (event, minute, resource string, ok bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return "", "", "", false
	}
	if r, has := m["resource"]; has {
		if json.Unmarshal(r, &resource) != nil || resource == "" || !e.hasResource(resource) {
			return "", "", "", false
		}
		delete(m, "resource")
	}
	if len(m) != 2 || json.Unmarshal(m["event"], &event) != nil || json.Unmarshal(m["minute"], &minute) != nil {
		return "", "", "", false
	}
	if !manifest.KnownEvent(event) || !e.declared[event] || !minuteRe.MatchString(minute) {
		return "", "", "", false
	}
	t, err := time.Parse(minuteLayout, minute)
	if err != nil || t.Before(time.Now().Add(-minuteSlack)) || t.After(time.Now().Add(2*time.Minute)) {
		return "", "", "", false
	}
	return event, minute, resource, true
}

// send hands the event to a sender goroutine and finishes the job as done at
// once, so the app's own jobs never wait on the endpoint.
func (e *Emitter) send(_ context.Context, j jobs.Job) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	select {
	case e.out <- j:
		e.busy++
	default:
		e.o.Log.Debug("event dropped", "event", "busy")
	}
	return nil
}

// Flush waits until every event handed to the sender is sent or dropped,
// or ctx is done.
func (e *Emitter) Flush(ctx context.Context) error {
	if e == nil || e.out == nil {
		return nil
	}
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	for {
		e.mu.Lock()
		n := e.busy
		e.mu.Unlock()
		if n == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// post makes one attempt.
func (e *Emitter) post(ctx context.Context, j jobs.Job) {
	event, minute, resource, ok := e.payloadOK(j.Payload)
	if !ok || !gateway.ValidTenant(j.Tenant) {
		e.o.Log.Debug("event dropped", "event", "malformed")
		return
	}
	e.mu.Lock()
	paused := time.Now().Before(e.pausedUntil)
	e.mu.Unlock()
	if paused {
		e.o.Log.Debug("event dropped", "event", event)
		return
	}
	body, _ := json.Marshal(struct {
		Event    string `json:"event"`
		Tenant   string `json:"tenant"`
		Minute   string `json:"minute"`
		Resource string `json:"resource,omitempty"`
	}{event, j.Tenant, minute, resource})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.o.URL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.o.Token)
	resp, err := e.client.Do(req)
	if err == nil {
		// The body is never read.
		resp.Body.Close()
	}
	if err != nil || resp.StatusCode >= 300 {
		e.mu.Lock()
		e.pausedUntil = time.Now().Add(pauseAfter)
		e.mu.Unlock()
		e.o.Log.Debug("event dropped", "event", event)
	}
}

func (e *Emitter) hasResource(key string) bool { return e.resources[key] }

// Close stops the sender once the events already handed to it are sent or
// dropped, and stops watching for expired tenants. Emit after Close queues
// jobs that are dropped when they run. It is safe to call more than once.
func (e *Emitter) Close() {
	if e == nil || e.out == nil {
		return
	}
	e.closeOnce.Do(func() {
		e.stopWatch()
		e.mu.Lock()
		e.closed = true
		e.mu.Unlock()
		close(e.out)
		<-e.done
	})
}
