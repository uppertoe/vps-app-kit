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
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/manifest"
)

// Name is one event of the vocabulary. Its field is unexported, so an app
// can only use the values below; there is no way to make a Name from text.
type Name struct{ s string }

// String is the event's wire name.
func (n Name) String() string { return n.s }

// The vocabulary.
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

// Options configure an Emitter. Both empty means events are off.
type Options struct {
	URL   string
	Token string
	Log   *slog.Logger
	// Client, if set, replaces the HTTP client, for tests. It must not
	// follow redirects.
	Client *http.Client
}

// FromEnv reads EVENTS_URL and EVENTS_TOKEN.
func FromEnv(log *slog.Logger) Options {
	return Options{URL: os.Getenv(EnvURL), Token: os.Getenv(EnvToken), Log: log}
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

// checkURL accepts only http://<service name or private IP>:<port>/<path>.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.Contains(raw, "#") || strings.Contains(raw, "?") {
		return fmt.Errorf("events: %s must be http://<service>:<port>/<path>, with no user, query or fragment", EnvURL)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return fmt.Errorf("events: %s needs a port", EnvURL)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return fmt.Errorf("events: %s has a port outside 1 to 65535", EnvURL)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !privateAddr(ip) {
			return fmt.Errorf("events: %s must name a private address", EnvURL)
		}
	} else if !serviceRe.MatchString(host) || strings.Contains(u.Host, "[") {
		return fmt.Errorf("events: %s must name a single Docker service, not %q", EnvURL, host)
	}
	return nil
}

// Emitter emits the app's declared events. The zero Emitter, and one with
// events off, emits nothing.
type Emitter struct {
	q        *jobs.Queue
	o        Options
	declared map[string]bool
	client   *http.Client
}

// New checks the options and registers the kit.event job on q. With both
// URL and Token empty, events are off: Emit does nothing and no job kind is
// registered. One set without the other, a URL that is not internal, or a
// short token is an error.
func New(q *jobs.Queue, m *manifest.Manifest, o Options) (*Emitter, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	e := &Emitter{o: o, declared: map[string]bool{}}
	if m != nil {
		for _, n := range m.Events {
			e.declared[n] = true
		}
	}
	switch {
	case o.URL == "" && o.Token == "":
		return e, nil
	case o.URL == "" || o.Token == "":
		return nil, fmt.Errorf("events: set both %s and %s, or neither", EnvURL, EnvToken)
	case len(o.Token) < MinToken || strings.IndexFunc(o.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0:
		return nil, fmt.Errorf("events: %s must hold at least %d bytes and no white space", EnvToken, MinToken)
	case q == nil:
		return nil, errors.New("events: New needs the job queue")
	}
	if err := checkURL(o.URL); err != nil {
		return nil, err
	}
	e.q = q
	e.client = o.Client
	if e.client == nil {
		e.client = &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		}
	}
	q.Handle(JobKind, e.send)
	return e, nil
}

// ErrUndeclared means Emit was given an event the app's app.yaml does not
// declare under events.
var ErrUndeclared = errors.New("events: the event is not declared under events in app.yaml")

type payload struct {
	Event  string `json:"event"`
	Minute string `json:"minute"`
}

// Emit queues the event for the tenant of the person in ctx, at the
// current minute. With events off, or no valid tenant, it does nothing.
func (e *Emitter) Emit(ctx context.Context, n Name) error {
	if e == nil || n.s == "" {
		return ErrUndeclared
	}
	if !e.declared[n.s] {
		return ErrUndeclared
	}
	if e.q == nil {
		return nil
	}
	id, _ := gateway.From(ctx)
	if !gateway.ValidTenant(id.Tenant) {
		return nil
	}
	minute := time.Now().UTC().Truncate(time.Minute).Format("2006-01-02T15:04Z")
	b, _ := json.Marshal(payload{Event: n.s, Minute: minute})
	// The job keeps the tenant in its own column; Emit passes only the
	// tenant on to the queue.
	jctx := gateway.WithIdentity(context.WithoutCancel(ctx), gateway.Identity{Tenant: id.Tenant})
	_, _, err := e.q.Enqueue(jctx, JobKind, b, jobs.Ephemeral(), jobs.MaxAttempts(1))
	return err
}

// send makes one attempt and always finishes the job as done.
func (e *Emitter) send(ctx context.Context, j jobs.Job) error {
	var p payload
	if err := json.Unmarshal(j.Payload, &p); err != nil || !gateway.ValidTenant(j.Tenant) {
		return nil
	}
	known := false
	for _, v := range manifest.EventVocabulary {
		known = known || v == p.Event
	}
	if !known {
		return nil
	}
	body, _ := json.Marshal(struct {
		Event  string `json:"event"`
		Tenant string `json:"tenant"`
		Minute string `json:"minute"`
	}{p.Event, j.Tenant, p.Minute})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.o.URL, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.o.Token)
	resp, err := e.client.Do(req)
	if err != nil {
		e.o.Log.Debug("event dropped", "event", p.Event)
		return nil
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		e.o.Log.Debug("event dropped", "event", p.Event, "status", resp.StatusCode)
	}
	return nil
}
