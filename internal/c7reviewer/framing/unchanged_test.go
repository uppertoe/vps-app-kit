// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// With FRAME_ANCESTOR and BUILT_URL unset (or set to the empty string, as a
// compose file's "FRAME_ANCESTOR=" line does), every route, header and body
// is as in v0.20.0, apart from X-Gateway-Assertion on /healthz and /readyz.
package framing

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/router"
)

// v020PageHeaders are the headers a public page sends on main.
var v020PageHeaders = []string{
	"Content-Length", "Content-Security-Policy", "Content-Type", "Cross-Origin-Opener-Policy",
	"Cross-Origin-Resource-Policy", "Date", "Permissions-Policy", "Referrer-Policy",
	"X-Content-Type-Options", "X-Release",
}

func offConfigs() map[string]cfg {
	return map[string]cfg{
		"unset":      {CatchAll: true},
		"empty":      {CatchAll: true, FrameAncestor: val(""), BuiltURL: val("")},
		"built only": {CatchAll: true, BuiltURL: val("https://docs.backbar.run/built")},
	}
}

func TestNothingSetLeavesRoutesUnchanged(t *testing.T) {
	ref := router.New(router.Options{PublicOrigin: publicURL, App: appName, Log: discard, MaxInFlight: -1})
	registerFixture(ref, true)
	want := ref.Table()
	if !strings.Contains(want, "/healthz") || strings.Contains(want, scriptPath) {
		t.Fatalf("the reference table is not v0.20.0's:\n%s", want)
	}
	for name, c := range offConfigs() {
		a := mustStart(t, c)
		if got := a.router.Table(); got != want {
			t.Errorf("%s: route table changed:\n got %s\nwant %s", name, got, want)
		}
		for _, r := range a.router.Routes() {
			if r.Path == scriptPath {
				t.Errorf("%s: %s is a route", name, scriptPath)
			}
		}
	}
}

func TestNothingSetLeavesResponsesUnchanged(t *testing.T) {
	for name, c := range offConfigs() {
		a := mustStart(t, c)
		for _, p := range []string{"/", "/boats", "/files/a%2Fb", scriptPath} {
			plain := a.get(t, p, noFetch)
			for _, h := range []map[string][]string{topLevel, framed} {
				r := a.get(t, p, h)
				if r.status != plain.status || r.body != plain.body {
					t.Errorf("%s: GET %s with %v: %d %q, without: %d %q", name, p, h, r.status, r.body, plain.status, plain.body)
				}
			}
			if strings.Contains(plain.body, "kit-frame") && p != scriptPath {
				t.Errorf("%s: GET %s carries the script tag", name, p)
			}
			var keys []string
			for k := range plain.header {
				keys = append(keys, k)
			}
			if got, want := strings.Join(sorted(keys), ","), strings.Join(v020PageHeaders, ","); got != want {
				t.Errorf("%s: GET %s headers\n got %s\nwant %s", name, p, got, want)
			}
		}
	}
}

// The Caddy snippet is generated from the routes, so it must not change.
func TestNothingSetLeavesTheCaddySnippetUnchanged(t *testing.T) {
	ref := router.New(router.Options{PublicOrigin: publicURL, App: appName, Log: discard, MaxInFlight: -1})
	registerFixture(ref, true)
	site := router.Site{Name: appName, Host: "bookings.{$DOMAIN}", Label: "Bookings"}
	want, err := ref.Caddy(site)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range offConfigs() {
		got, err := mustStart(t, c).router.Caddy(site)
		if err != nil || got != want {
			t.Errorf("%s: Caddy snippet changed (%v):\n%s", name, err, got)
		}
	}
}

func sorted(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}
