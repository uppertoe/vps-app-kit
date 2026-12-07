// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// Rules the design's revision settled, and one it still leaves open
// (TestGap*).
package framing

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/router"
)

// With no script route, the Caddy snippet is the same with framing on.
func TestCaddySnippetUnchangedWithFramingOn(t *testing.T) {
	site := router.Site{Name: appName, Host: "bookings.{$DOMAIN}", Label: "Bookings"}
	off, err := mustStart(t, cfg{CatchAll: true}).router.Caddy(site)
	if err != nil {
		t.Fatal(err)
	}
	on, err := mustStart(t, cfg{CatchAll: true, FrameAncestor: val(desk)}).router.Caddy(site)
	if err != nil || on != off {
		t.Fatalf("the snippet changes with framing on (%v):\n%s", err, on)
	}
}

// The 303 is never stored, and with framing on every response varies on the
// two headers that decide between the redirect and the page.
func TestRedirectNoStoreAndVary(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	if cc := a.get(t, "/boats", topLevel).header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("the 303 carries Cache-Control %q", cc)
	}
	for _, p := range []string{"/", "/boats", "/members", "/healthz", "/nope"} {
		for _, h := range []map[string][]string{topLevel, framed, noFetch} {
			vary := strings.ToLower(strings.Join(a.get(t, p, h).header.Values("Vary"), ","))
			if !strings.Contains(vary, "sec-fetch-dest") || !strings.Contains(vary, "sec-fetch-mode") {
				t.Errorf("GET %s %v: Vary %q", p, h, vary)
			}
		}
	}
}

// Paths and queries the revision serves as they are instead of redirecting.
func TestRedirectServesAsIsWhatTheDeskWouldRefuse(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	for _, target := range []string{
		"/" + strings.Repeat("a", 400),        // escaped path of 401
		"/" + strings.Repeat("%C3%A9", 70),    // 421 escaped, 141 decoded
		"/boats?" + strings.Repeat("q", 1025), // query over 1024
		"/boats/",                             // path.Clean changes it
		"//evil.example",
		"/a//b",
		"/a/./b",
		"/a/../b",
		"/a/%2e%2e/b",
		"/a/%2E%2E/b",
		"/%2e",
		"/a%2Eb",
	} {
		// Go's ServeMux answers a path it would clean with its own 307 to the
		// cleaned path on this host, framing on or off; any other redirect,
		// and any Location that leaves the host, is refused.
		if r := a.raw(t, "GET", target, topLevel); r.status == 303 || func(loc string) bool {
			return loc != "" && (!strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") || strings.HasPrefix(loc, "/\\"))
		}(r.header.Get("Location")) {
			t.Errorf("%.60q: redirected %d to %.80q", target, r.status, r.header.Get("Location"))
		}
	}
	// The boundaries themselves are redirected.
	for _, target := range []string{"/" + strings.Repeat("a", 399), "/boats?" + strings.Repeat("q", 1024)} {
		r := a.raw(t, "GET", target, topLevel)
		if r.status != 303 {
			t.Errorf("%.40q at the limit: %d", target, r.status)
			continue
		}
		pinned(t, target, r.header.Get("Location"))
	}
}

// Sec-Fetch-Dest and Sec-Fetch-Mode must be exactly document and navigate.
func TestRedirectNeedsExactFetchValues(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	for _, h := range []map[string][]string{
		{"Sec-Fetch-Dest": {"Document"}, "Sec-Fetch-Mode": {"navigate"}},
		// "document " is left out: HTTP defines a field value without its
		// trailing white space, so it is "document".
		{"Sec-Fetch-Dest": {"document"}, "Sec-Fetch-Mode": {"NAVIGATE"}},
		{"Sec-Fetch-Dest": {"document", "iframe"}, "Sec-Fetch-Mode": {"navigate"}},
		{"Sec-Fetch-Dest": {"iframe", "document"}, "Sec-Fetch-Mode": {"navigate"}},
		{"Sec-Fetch-Dest": {"document,iframe"}, "Sec-Fetch-Mode": {"navigate"}},
	} {
		if r := a.raw(t, "GET", "/boats", h); r.status == 303 {
			t.Errorf("%v redirected", h)
		}
	}
}

// gateway.EffectiveMode is process-wide, recorded by router.New. A second
// router built in the same process (an internal listener, a test, a later
// refactor) must not make the header claim more protection than the app's
// routes have. The revision does not say which router wins; reporting the
// weakest, or refusing a second differing router, are both safe. Last
// writer wins is not: an off router followed by an enforce one would
// report "enforce" for routes that check nothing.
func TestGapEffectiveModeWithTwoRouters(t *testing.T) {
	a := mustStart(t, cfg{Mode: gateway.AssertionOff})
	v, _, _ := verifier(t, gateway.AssertionEnforce)
	func() {
		defer func() { _ = recover() }() // a refusal is acceptable
		router.New(router.Options{PublicOrigin: publicURL, App: appName, Assertion: v, Log: discard, MaxInFlight: -1})
	}()
	// /healthz is served by the router itself, so it reports the serving
	// router's mode; /readyz, answered before any router, may not.
	if got := a.get(t, "/healthz", nil).header.Get(headerAssertion); got == "enforce" {
		t.Fatalf("an off router reports %q after a second router was built in enforce", got)
	}
}
