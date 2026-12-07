// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// The Content-Security-Policy with framing off (byte for byte as v0.20.0) and
// on (only frame-ancestors changes), on every kind of route.
package framing

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// v020CSP is secure.CSP as it stands on main (v0.20.0), written out so that a
// change to secure.CSP itself cannot move the expectation with it.
const v020CSP = "default-src 'self'; script-src 'self' 'nonce-%s'; style-src 'self'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; " +
	"form-action 'self'; frame-ancestors %s; base-uri 'none'"

var nonceRe = regexp.MustCompile(`'nonce-([A-Za-z0-9_-]+)'`)

func nonceOf(t *testing.T, csp string) string {
	t.Helper()
	m := nonceRe.FindStringSubmatch(csp)
	if m == nil {
		t.Fatalf("no nonce in CSP %q", csp)
	}
	return m[1]
}

// The routes whose responses carry the kit's security headers today: a
// public page, a gated page refused for want of identity, a write, a webhook
// and the health check.
var cspRoutes = []struct{ method, path string }{
	{"GET", "/"},
	{"GET", "/boats"},
	{"GET", "/members"},
	{"POST", "/bookings"},
	{"POST", "/hooks/github"},
	{"GET", "/healthz"},
}

func checkCSP(t *testing.T, a *app, ancestors string) {
	t.Helper()
	for _, rt := range cspRoutes {
		r := a.do(t, rt.method, rt.path, nil)
		got := r.header.Values("Content-Security-Policy")
		if len(got) != 1 {
			t.Errorf("%s %s: %d CSP headers, want 1: %q", rt.method, rt.path, len(got), got)
			continue
		}
		want := fmt.Sprintf(v020CSP, nonceOf(t, got[0]), ancestors)
		if got[0] != want {
			t.Errorf("%s %s CSP:\n got %s\nwant %s", rt.method, rt.path, got[0], want)
		}
		if strings.Count(got[0], "frame-ancestors") != 1 {
			t.Errorf("%s %s: frame-ancestors appears more than once: %s", rt.method, rt.path, got[0])
		}
		if r.header.Get("X-Frame-Options") != "" {
			t.Errorf("%s %s: X-Frame-Options is set (%q); the design sets none", rt.method, rt.path, r.header.Get("X-Frame-Options"))
		}
	}
}

func TestCSPWithFramingOffIsByteIdentical(t *testing.T) {
	checkCSP(t, mustStart(t, cfg{}), "'none'")
}

// BUILT_URL alone turns nothing on.
func TestCSPWithOnlyBuiltURLIsByteIdentical(t *testing.T) {
	checkCSP(t, mustStart(t, cfg{BuiltURL: val("https://docs.backbar.run/how-this-was-built")}), "'none'")
}

func TestCSPWithFramingOnChangesOnlyFrameAncestors(t *testing.T) {
	checkCSP(t, mustStart(t, cfg{FrameAncestor: val(desk)}), desk)
}

// The desk's origin appears in the policy once, and nowhere a script, a
// connection or a form could use it.
func TestCSPWithFramingOnNamesTheDeskOnlyInFrameAncestors(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk)})
	csp := a.get(t, "/boats", nil).header.Get("Content-Security-Policy")
	if strings.Count(csp, desk) != 1 {
		t.Fatalf("the desk's origin appears %d times: %s", strings.Count(csp, desk), csp)
	}
	for _, d := range strings.Split(csp, ";") {
		d = strings.TrimSpace(d)
		if strings.Contains(d, desk) && !strings.HasPrefix(d, "frame-ancestors ") {
			t.Fatalf("the desk's origin is in %q", d)
		}
	}
}
