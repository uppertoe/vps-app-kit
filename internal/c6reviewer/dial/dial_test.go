// target: internal/c6reviewer/dial (package dial_test)
//
// Where an event can go. These tests use the dial seam (fixture.
// OptionsWithDial, which the design does not name: see the findings) so
// that the URL can name a Docker service, as in production, rather than
// loopback, which Go's proxy rules always exempt.
package dial_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

type dials struct {
	mu    sync.Mutex
	addrs []string
}

func (d *dials) record(a string) {
	d.mu.Lock()
	d.addrs = append(d.addrs, a)
	d.mu.Unlock()
}

func (d *dials) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

type fakeRemote struct {
	net.Conn
	remote net.Addr
}

func (f fakeRemote) RemoteAddr() net.Addr { return f.remote }

func rig(t *testing.T, dial fixture.Dialer) (*events.Emitter, *fixture.Rig) {
	t.Helper()
	db := fixture.OpenDB(t)
	q, lb := fixture.NewQueue(t, db, 1)
	e, err := fixture.New(q, fixture.TeamScopedWith(t, "events: [booking.made]\n"),
		fixture.OptionsWithDial("http://frontdesk:8080/events/in", fixture.Token, dial))
	if err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, q)
	return e, &fixture.Rig{DB: db, Q: q, QueueLog: lb, E: e}
}

// The proxy settings in the environment are ignored: the only address
// dialled is the configured one, and the proxy receives nothing.
func TestProxyEnvironmentIgnored(t *testing.T) {
	proxy := fixture.NewEndpoint(t, fixture.Behaviour{Status: 200})
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "http://"+proxy.Addr)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	ep := fixture.NewEndpoint(t, fixture.Behaviour{})
	var d dials
	e, r := rig(t, func(ctx context.Context, network, address string) (net.Conn, error) {
		d.record(address)
		var nd net.Dialer
		if address != "frontdesk:8080" {
			return nd.DialContext(ctx, network, proxy.Addr)
		}
		return nd.DialContext(ctx, network, ep.Addr)
	})
	_ = fixture.Emit(fixture.Member("alpha"), e, events.BookingMade)
	r.Settled(t)
	// The job hands the event to the sender, so the request follows the
	// job's completion by a moment.
	fixture.Eventually(t, 5*time.Second, "the request", func() bool { return len(ep.Requests()) == 1 })
	for _, a := range d.list() {
		if a != "frontdesk:8080" {
			t.Errorf("dialled %q, not the configured endpoint", a)
		}
	}
	if n := proxy.Conns(); n != 0 {
		t.Errorf("the proxy received %d connections", n)
	}
	if n := len(ep.Requests()); n != 1 {
		t.Errorf("the endpoint received %d requests, want 1", n)
	}
}

// A service name can resolve anywhere: Docker's resolver forwards a name
// it does not know to the host's DNS. After dialling, a remote that is not
// private or loopback is closed with nothing written, as C5's capture
// transport does (finding: post-dial check).
func TestPublicRemoteGetsNothing(t *testing.T) {
	for _, remote := range []string{"8.8.8.8:8080", "100.64.0.1:8080", "169.254.169.254:80", "[2001:4860:4860::8888]:8080"} {
		t.Run(remote, func(t *testing.T) {
			ep := fixture.NewEndpoint(t, fixture.Behaviour{})
			ap := net.TCPAddrFromAddrPort(mustAddrPort(t, remote))
			e, r := rig(t, func(ctx context.Context, network, _ string) (net.Conn, error) {
				var nd net.Dialer
				c, err := nd.DialContext(ctx, network, ep.Addr)
				if err != nil {
					return nil, err
				}
				return fakeRemote{Conn: c, remote: ap}, nil
			})
			_ = fixture.Emit(fixture.Member("alpha"), e, events.BookingMade)
			rows := r.Settled(t)
			time.Sleep(200 * time.Millisecond)
			if raw := ep.Raw(); len(raw) != 0 {
				t.Errorf("%d bytes written to a connection whose remote is %s", len(raw), remote)
			}
			if len(rows) != 1 || rows[0].State != "done" || rows[0].Attempts != 1 {
				t.Errorf("job %+v, want done after one attempt", rows)
			}
		})
	}
}

// One event, one dial: a failed dial is not retried, by the handler or by
// the HTTP transport.
func TestOneDialPerEvent(t *testing.T) {
	var d dials
	e, r := rig(t, func(_ context.Context, _, address string) (net.Conn, error) {
		d.record(address)
		return nil, errors.New("connection refused")
	})
	_ = fixture.Emit(fixture.Member("alpha"), e, events.BookingMade)
	rows := r.Settled(t)
	time.Sleep(400 * time.Millisecond)
	if n := len(d.list()); n != 1 {
		t.Errorf("%d dials for one event, want 1", n)
	}
	if len(rows) != 1 || rows[0].State != "done" || rows[0].Attempts != 1 {
		t.Errorf("job %+v, want done after one attempt", rows)
	}
}
