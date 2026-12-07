// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// The assertion mode: X-Gateway-Assertion on /healthz and /readyz in each
// mode, ready or not, and nowhere else; and the -healthcheck line that the
// host collector reads from Docker's health log (design section 5).
//
// The healthcheck is tested through serve.HealthcheckTo (the revision's
// seam); serve.Healthcheck only calls os.Exit on its result.
package framing

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

var modes = []gateway.AssertionMode{gateway.AssertionOff, gateway.AssertionWarn, gateway.AssertionEnforce}

// allowedHealthHeaders are the only headers /readyz and /healthz may send.
var allowedHealthHeaders = map[string]bool{
	"Cache-Control": true, "Content-Type": true, "Content-Length": true, "Date": true,
	"X-Content-Type-Options": true, "X-Release": true, headerAssertion: true, "Allow": true,
	// /healthz goes through secure.Headers, as in v0.20.0.
	"Content-Security-Policy": true, "Referrer-Policy": true, "Cross-Origin-Opener-Policy": true,
	"Cross-Origin-Resource-Policy": true, "Permissions-Policy": true,
}

func TestAssertionHeaderOnHealthAndReadiness(t *testing.T) {
	for _, m := range modes {
		for _, ready := range []bool{true, false} {
			t.Run(m.String()+map[bool]string{true: " ready", false: " not ready"}[ready], func(t *testing.T) {
				var r func(context.Context) error
				if !ready {
					r = func(context.Context) error { return errors.New("database at /data/app.db is locked") }
				}
				a := mustStart(t, cfg{Mode: m, Ready: r})
				_, keysPath, kid := verifier(t, m) // a second key set, to show nothing of either leaks
				for _, req := range []struct{ method, path string }{
					{"GET", "/readyz"}, {"HEAD", "/readyz"}, {"POST", "/readyz"},
					{"GET", "/healthz"}, {"HEAD", "/healthz"},
				} {
					res := a.do(t, req.method, req.path, nil)
					if got := res.header.Values(headerAssertion); len(got) != 1 || got[0] != m.String() {
						t.Errorf("%s %s (%d): %s = %q, want %q", req.method, req.path, res.status, headerAssertion, got, m.String())
					}
					for k, vs := range res.header {
						if !allowedHealthHeaders[k] {
							t.Errorf("%s %s sends a new header %s: %q", req.method, req.path, k, vs)
						}
						for _, v := range vs {
							for _, secret := range []string{issuer, "signin", keysPath, "signing-keys", kid, "/data/app.db"} {
								if strings.Contains(v, secret) {
									t.Errorf("%s %s header %s reveals %q", req.method, req.path, k, secret)
								}
							}
						}
					}
					if req.method == "GET" && req.path == "/readyz" {
						want := map[bool]string{true: "ready\n", false: "not ready\n"}[ready]
						if res.body != want {
							t.Errorf("/readyz body %q, want %q", res.body, want)
						}
					}
				}
				// Only those two paths carry the header.
				for _, p := range []string{"/", "/boats", "/members", "/nope"} {
					if v := a.get(t, p, nil).header.Get(headerAssertion); v != "" {
						t.Errorf("GET %s carries %s: %q", p, headerAssertion, v)
					}
				}
			})
		}
	}
}

// The header is the router's effective mode even when the app wraps the
// router in middleware of its own before handing it to serve. A serve that
// learns the mode by asserting on the handler's type would read "off" here.
func TestAssertionHeaderThroughAWrappedRouter(t *testing.T) {
	wrap := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) })
	}
	for _, m := range modes {
		a := mustStart(t, cfg{Mode: m, Wrap: wrap})
		for _, p := range []string{"/readyz", "/healthz"} {
			if got := a.get(t, p, nil).header.Get(headerAssertion); got != m.String() {
				t.Errorf("wrapped router in %s: %s says %q", m, p, got)
			}
		}
	}
}

// --- the -healthcheck line ---

// runHealthcheck runs serve.HealthcheckTo and returns its stdout and status.
func runHealthcheck(t *testing.T, addr string) (string, int) {
	t.Helper()
	var out, errb strings.Builder
	code := healthcheck(addr, &out, &errb)
	return out.String(), code
}

func fakeHealth(t *testing.T, status int, values []string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		for _, v := range values {
			w.Header().Add(headerAssertion, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("ok\n"))
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	return ":" + port
}

func TestHealthcheckPrintsTheEffectiveMode(t *testing.T) {
	for _, m := range modes {
		out, code := runHealthcheck(t, fakeHealth(t, 200, []string{m.String()}))
		if want := "gateway-assertion=" + m.String() + "\n"; out != want || code != 0 {
			t.Errorf("header %q: stdout %q exit %d, want %q exit 0", m.String(), out, code, want)
		}
	}
}

// Anything but exactly one of the three values prints nothing, and the exit
// status is decided by the status code alone, as before.
func TestHealthcheckPrintsNothingForAnUnusableHeader(t *testing.T) {
	for _, vs := range [][]string{
		nil, {""}, {"on"}, {"ENFORCE"}, {"Enforce"}, // " enforce" and "enforce " are left out: HTTP defines a field value
		// without its leading and trailing white space, so they are "enforce".
		{"enforce; kid=abc"}, {"enforce,warn"}, {"enforce", "warn"}, {"enforce", "enforce"},
		{"enforce "}, {"gateway-assertion=enforce"}, {"off\nkid=abc"},
		{strings.Repeat("a", 4096)},
	} {
		out, code := runHealthcheck(t, fakeHealth(t, 200, vs))
		if out != "" {
			t.Errorf("header %q: stdout %q, want nothing", vs, out)
		}
		if code != 0 {
			t.Errorf("header %q: exit %d, want 0 (the status was 200)", vs, code)
		}
	}
}

func TestHealthcheckExitStatusIsUnchanged(t *testing.T) {
	// Not healthy: exit 1 as before, and the line is printed whatever the
	// status (revision, finding 4).
	out, code := runHealthcheck(t, fakeHealth(t, 503, []string{"enforce"}))
	if code != 1 || out != "gateway-assertion=enforce\n" {
		t.Errorf("503: stdout %q exit %d, want the line and 1", out, code)
	}
	out, code = runHealthcheck(t, fakeHealth(t, 503, []string{"bogus"}))
	if code != 1 || out != "" {
		t.Errorf("503 with a bad header: stdout %q exit %d", out, code)
	}
	// Nothing listening: exit 1, no line.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close()
	out, code = runHealthcheck(t, ":"+port)
	if code != 1 || out != "" {
		t.Errorf("no server: stdout %q exit %d, want nothing and 1", out, code)
	}
}

// End to end: the healthcheck against the real server prints the router's
// mode, and nothing that names a key.
func TestHealthcheckAgainstTheRealServer(t *testing.T) {
	for _, m := range modes {
		a := mustStart(t, cfg{Mode: m})
		_, port, _ := net.SplitHostPort(a.addr)
		out, code := runHealthcheck(t, ":"+port)
		if want := "gateway-assertion=" + m.String() + "\n"; out != want || code != 0 {
			t.Errorf("%s: stdout %q exit %d, want %q exit 0", m, out, code, want)
		}
	}
}
