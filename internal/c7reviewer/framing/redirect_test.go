// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// The top-level redirect into the desk: the destination's origin is pinned
// to FRAME_ANCESTOR whatever the request holds, the path and query survive
// escaped, and nothing that is not a top-level GET or HEAD is redirected.
package framing

import (
	"net/url"
	"strings"
	"testing"
)

// pinned checks a Location as a browser would resolve it against the app's
// own URL: the origin is the desk's and the path stays under /<app>/.
func pinned(t *testing.T, target, loc string) {
	t.Helper()
	if strings.ContainsAny(loc, "\r\n\\ \t") {
		t.Fatalf("%s: Location %q holds a raw CR, LF, backslash or space", target, loc)
	}
	if !strings.HasPrefix(loc, desk+"/"+appName+"/") {
		t.Fatalf("%s: Location %q does not start with %s/%s/", target, loc, desk, appName)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("%s: Location %q does not parse: %v", target, loc, err)
	}
	base, _ := url.Parse(publicURL + "/")
	res := base.ResolveReference(u)
	if res.Scheme+"://"+res.Host != desk || res.User != nil {
		t.Fatalf("%s: Location %q resolves to the origin %s://%s", target, loc, res.Scheme, res.Host)
	}
}

func TestRedirectTopLevelVisitIntoTheDesk(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	cases := []struct{ target, want string }{
		{"/", desk + "/bookings/"},
		{"/boats", desk + "/bookings/boats"},
		{"/boats?day=2026-12-12", desk + "/bookings/boats?day=2026-12-12"},
		{"/boats?q=a%20b&x=%26", desk + "/bookings/boats?q=a%20b&x=%26"},
		{"/files/a%2Fb", desk + "/bookings/files/a%2Fb"},
		{"/files/caf%C3%A9", desk + "/bookings/files/caf%C3%A9"},
		{"/members", desk + "/bookings/members"},
	}
	for _, tc := range cases {
		for _, m := range []string{"GET", "HEAD"} {
			r := a.raw(t, m, tc.target, topLevel)
			if r.status != 303 {
				t.Errorf("%s %s top-level: %d, want 303", m, tc.target, r.status)
				continue
			}
			if loc := r.header.Get("Location"); loc != tc.want {
				t.Errorf("%s %s: Location %q, want %q", m, tc.target, loc, tc.want)
			}
			pinned(t, tc.target, r.header.Get("Location"))
			if strings.Contains(r.body, "path=") {
				t.Errorf("%s %s: the redirect carries the app's page", m, tc.target)
			}
		}
	}
}

// Request targets that try to move the destination off the desk's origin.
func TestRedirectCannotLeaveTheDesk(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	for _, target := range []string{
		"//evil.example",
		"//evil.example/x",
		"///evil.example",
		"/\\evil.example",
		"/\\\\evil.example",
		"/%5Cevil.example",
		"/%2F%2Fevil.example",
		"/%2f%2fevil.example",
		"/x/..%2F..%2F..%2Fevil.example",
		"/@evil.example",
		"/x@evil.example",
		"/:@evil.example",
		"/%0d%0aSet-Cookie:%20a=1",
		"/boats?%0d%0aSet-Cookie:%20a=1",
		"/boats?next=//evil.example",
		"/boats?next=https://evil.example",
		"/" + strings.Repeat("a", 8000),
		"/boats?" + strings.Repeat("q=1&", 4000),
		"http://evil.example/boats",
		"https://evil.example/boats",
	} {
		r := a.raw(t, "GET", target, topLevel)
		if r.header.Get("Set-Cookie") != "" {
			t.Errorf("%q: the response sets a cookie", target)
		}
		if r.status != 303 {
			// Go may refuse or clean some targets itself; that is safe as
			// long as nothing points elsewhere.
			if loc := r.header.Get("Location"); loc != "" && !strings.HasPrefix(loc, desk+"/") && !strings.HasPrefix(loc, "/") {
				t.Errorf("%q: %d to %q", target, r.status, loc)
			}
			continue
		}
		pinned(t, target, r.header.Get("Location"))
	}
}

// Dot segments in the path must not walk the destination out of /<app>/ on
// the desk once a browser resolves them (defensive; the origin stays pinned
// either way, so this is about the desk's own routes).
func TestRedirectDotSegmentsStayUnderTheApp(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	for _, target := range []string{"/x/%2e%2e/%2e%2e/admin", "/x/../../admin", "/%2E%2E/logout"} {
		r := a.raw(t, "GET", target, topLevel)
		if r.status != 303 {
			continue
		}
		u, _ := url.Parse(r.header.Get("Location"))
		base, _ := url.Parse(publicURL + "/")
		res := base.ResolveReference(u)
		// net/url resolves literal dot segments; a browser also treats
		// %2e%2e as one, so check the escaped form too.
		p := strings.ToLower(res.EscapedPath())
		if !strings.HasPrefix(res.Path, "/"+appName+"/") || strings.Contains(p, "/%2e%2e") || strings.Contains(p, "/%2e/") {
			t.Errorf("%q redirects to %q, which a browser resolves outside /%s/", target, r.header.Get("Location"), appName)
		}
	}
}

// Nothing but a top-level GET or HEAD is redirected.
func TestRedirectOnlyTopLevelNavigations(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	type c struct {
		name, method, path string
		h                  map[string][]string
	}
	for _, tc := range []c{
		{"framed load", "GET", "/boats", framed},
		{"framed <frame>", "GET", "/boats", merge(framed, map[string][]string{"Sec-Fetch-Dest": {"frame"}})},
		{"embed", "GET", "/boats", map[string][]string{"Sec-Fetch-Dest": {"embed"}, "Sec-Fetch-Mode": {"navigate"}}},
		{"object", "GET", "/boats", map[string][]string{"Sec-Fetch-Dest": {"object"}, "Sec-Fetch-Mode": {"navigate"}}},
		{"no Sec-Fetch", "GET", "/boats", noFetch},
		{"Dest only", "GET", "/boats", map[string][]string{"Sec-Fetch-Dest": {"document"}}},
		{"Mode only", "GET", "/boats", map[string][]string{"Sec-Fetch-Mode": {"navigate"}}},
		{"htmx fetch", "GET", "/boats", map[string][]string{"Sec-Fetch-Dest": {"empty"}, "Sec-Fetch-Mode": {"cors"}, "HX-Request": {"true"}}},
		{"document no-cors", "GET", "/boats", map[string][]string{"Sec-Fetch-Dest": {"document"}, "Sec-Fetch-Mode": {"no-cors"}}},
		{"POST", "POST", "/bookings", merge(topLevel, map[string][]string{"Origin": {publicURL}, "Sec-Fetch-Site": {"same-origin"}})},
		{"PUT", "PUT", "/boats", topLevel},
		{"OPTIONS", "OPTIONS", "/boats", topLevel},
		{"healthz", "GET", "/healthz", topLevel},
		{"readyz", "GET", "/readyz", topLevel},
		{"webhook GET", "GET", "/hooks/github", topLevel},
		{"webhook POST", "POST", "/hooks/github", topLevel},
		{"kit internal", "GET", "/_kit/lifecycle", topLevel},
	} {
		r := a.do(t, tc.method, tc.path, tc.h)
		if r.status == 303 || r.header.Get("Location") != "" {
			t.Errorf("%s (%s %s): redirected %d to %q", tc.name, tc.method, tc.path, r.status, r.header.Get("Location"))
		}
	}
	if r := a.get(t, "/_kit/lifecycle", topLevel); r.status != 404 {
		t.Errorf("/_kit/ answered %d to a top-level visit, want 404", r.status)
	}
}

// The desk frames the app at the deep link's path; the framed request, and
// every navigation inside the frame (sign-in return included), is served,
// so there is no loop.
func TestNoLoopWhenTheDeskFramesTheApp(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	first := a.raw(t, "GET", "/boats?day=2", topLevel)
	if first.status != 303 {
		t.Fatalf("top-level: %d", first.status)
	}
	// The desk renders an iframe whose src is the app origin plus the path.
	u, _ := url.Parse(first.header.Get("Location"))
	inner := strings.TrimPrefix(u.EscapedPath(), "/"+appName)
	if u.RawQuery != "" {
		inner += "?" + u.RawQuery
	}
	for _, h := range []map[string][]string{
		framed,
		merge(framed, map[string][]string{"Sec-Fetch-Site": {"same-origin"}}),
		merge(framed, map[string][]string{"Sec-Fetch-Site": {"cross-site"}}),
	} {
		r := a.raw(t, "GET", inner, h)
		if r.status != 200 {
			t.Fatalf("the framed load of %s: %d %q", inner, r.status, r.header.Get("Location"))
		}
	}
}

// With framing off, a top-level visit is served as before.
func TestNoRedirectWithFramingOff(t *testing.T) {
	for _, c := range []cfg{{CatchAll: true}, {CatchAll: true, BuiltURL: val("https://docs.backbar.run/built")}} {
		a := mustStart(t, c)
		for _, p := range []string{"/", "/boats", "/boats?day=2", "//evil.example"} {
			r := a.raw(t, "GET", p, topLevel)
			if r.status == 303 || strings.HasPrefix(r.header.Get("Location"), "https://") {
				t.Errorf("framing off: %s redirected %d to %q", p, r.status, r.header.Get("Location"))
			}
		}
	}
}
