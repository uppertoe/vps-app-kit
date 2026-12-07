package egress

// Handbook case HB-016 (regression-mining register, vps-base-template
// docs/assurance/regression-mining): a credential sent to one declared host
// never reaches another declared host through a redirect. Upstream:
// GO-2025-3420, where Go's client sent sensitive headers after a redirect to
// another domain. The kit's client relies on Go's own redirect handling, so
// this pins that behaviour for the kit's client as built.

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// seen records the credential headers each host received.
type seen struct {
	mu   sync.Mutex
	hdrs map[string]http.Header
}

func (s *seen) record(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hdrs[strings.Split(r.Host, ":")[0]+r.URL.Path] = r.Header.Clone()
}

func (s *seen) get(key string) http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hdrs[key]
}

// redirectServer serves a.example.com and b.example.com on one loopback
// listener (the test certificate covers *.example.com): /to-b and /to-a
// redirect to the other host or the same one, and /land records what
// arrived.
func redirectServer(t *testing.T) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{hdrs: map[string]http.Header{}}
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		switch r.URL.Path {
		case "/to-b":
			http.Redirect(w, r, "https://b.example.com:"+port+"/land", http.StatusFound)
		case "/to-a":
			http.Redirect(w, r, "https://a.example.com:"+port+"/land", http.StatusFound)
		case "/to-b-hop":
			// GO-2025-3420's shape: a cross-domain hop, then a same-domain one.
			http.Redirect(w, r, "https://b.example.com:"+port+"/hop", http.StatusFound)
		case "/hop":
			http.Redirect(w, r, "/chain-land", http.StatusFound)
		default:
			s.record(r)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

// clientFor is the kit's client for both hosts, dialling the test listener
// and trusting its certificate.
func clientFor(t *testing.T, srv *httptest.Server) *http.Client {
	t.Helper()
	c := New([]string{"a.example.com", "b.example.com"})
	tr := c.Transport.(guard).next.(*http.Transport)
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	addr := srv.Listener.Addr().String()
	d := &net.Dialer{}
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
	return c
}

// leaksAcrossHosts sends a request with credentials to a.example.com that
// redirects to b.example.com, and another that redirects to b.example.com
// and then, within b, again (GO-2025-3420's chain), and reports which
// credential headers b.example.com received at the end of either; sameHost reports what a.example.com received
// after a redirect to itself, as the positive control.
func leaksAcrossHosts(t *testing.T, c *http.Client, srv *httptest.Server, s *seen) (leaked []string, sameHost http.Header) {
	t.Helper()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	send := func(path string) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://a.example.com:"+port+path, nil)
		req.Header.Set("Authorization", "Bearer token-for-a")
		req.Header.Set("Cookie", "session=cookie-for-a")
		req.Header.Set("X-Api-Key", "not-a-credential-header")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		resp.Body.Close()
	}
	send("/to-b")
	send("/to-a")
	send("/to-b-hop")
	for _, key := range []string{"b.example.com/land", "b.example.com/chain-land"} {
		got := s.get(key)
		if got == nil {
			t.Fatalf("the redirect to %s never arrived, so the check proves nothing", key)
		}
		for _, h := range []string{"Authorization", "Cookie", "Www-Authenticate", "Proxy-Authorization"} {
			if got.Get(h) != "" {
				leaked = append(leaked, key+" "+h)
			}
		}
	}
	return leaked, s.get("a.example.com/land")
}

func TestRedirectDropsCredentialsBetweenDeclaredHosts(t *testing.T) {
	allowPrivate = true
	defer func() { allowPrivate = false }()
	srv, s := redirectServer(t)
	leaked, same := leaksAcrossHosts(t, clientFor(t, srv), srv, s)
	if len(leaked) > 0 {
		t.Errorf("a redirect from a.example.com to b.example.com carried %v", leaked)
	}
	// Positive control: a redirect within the same host keeps the request's
	// headers, so the check above is not passing because nothing is sent.
	if same == nil || same.Get("Authorization") != "Bearer token-for-a" {
		t.Errorf("a redirect within a.example.com lost its Authorization header: %v", same)
	}
}

// The check notices a client that copies credentials onto every redirect,
// as a hand-written CheckRedirect might.
func TestRedirectCredentialCheckDetectsALeak(t *testing.T) {
	allowPrivate = true
	defer func() { allowPrivate = false }()
	srv, s := redirectServer(t)
	c := clientFor(t, srv)
	inner := c.CheckRedirect
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		for _, h := range []string{"Authorization", "Cookie"} {
			r.Header.Set(h, via[0].Header.Get(h))
		}
		return inner(r, via)
	}
	if leaked, _ := leaksAcrossHosts(t, c, srv, s); len(leaked) == 0 {
		t.Fatal("a client that copies credentials onto a redirect was not noticed")
	}
}

// The check notices GO-2025-3420's own shape: credentials dropped on the
// cross-domain hop and put back on the next hop within the new host, as Go
// before 1.22.11 and 1.23.5 did. Only the chain's landing page sees them, so
// this fails unless the chain case is in the check.
func TestRedirectCredentialCheckDetectsTheChainLeak(t *testing.T) {
	allowPrivate = true
	defer func() { allowPrivate = false }()
	srv, s := redirectServer(t)
	c := clientFor(t, srv)
	inner := c.CheckRedirect
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if prev := via[len(via)-1]; len(via) > 1 && prev.URL.Host == r.URL.Host {
			for _, h := range []string{"Authorization", "Cookie"} {
				r.Header.Set(h, via[0].Header.Get(h))
			}
		}
		return inner(r, via)
	}
	leaked, _ := leaksAcrossHosts(t, c, srv, s)
	if len(leaked) == 0 {
		t.Fatal("a client that puts credentials back on a same-host hop after a cross-domain one was not noticed")
	}
	for _, l := range leaked {
		if !strings.HasPrefix(l, "b.example.com/chain-land ") {
			t.Errorf("the leak should reach only the chain's landing page, got %q", l)
		}
	}
}
