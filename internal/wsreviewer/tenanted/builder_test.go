package tenanted_test

// The builder's tests for the points the reviewer raised after the
// contract: a refusal with 403 still compares and resets the marker, and a
// webhook route neither reads nor resets it.

import (
	"net/http"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// A request the route's level refuses (403) is still compared with the
// marker first: the previous person's cookies are ended in the refusal.
func TestForbiddenRequestStillResetsTheMarker(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	ran := 0
	a.rt.HandleFunc("GET /admin", access.Role("admin"), func(http.ResponseWriter, *http.Request) { ran++ })
	mk, pref := a.prefFor(t, alice)
	resp := a.do(a.request("GET", "/admin", bob, mk, pref))
	if resp.StatusCode != http.StatusForbidden || ran != 0 {
		t.Fatalf("bob on an admin page: %d, ran %d; want 403 and no handler", resp.StatusCode, ran)
	}
	if !expired(resp, a.pref.Name()) {
		t.Errorf("the refusal did not end alice's cookie: %v", resp.Header.Values("Set-Cookie"))
	}
	if m := set(resp, marker); m == nil || m.Value == "" || m.Value == mk.Value {
		t.Errorf("the refusal wrote no fresh marker: %v", m)
	}
	// With an equal marker, a refusal changes nothing.
	resp = a.do(a.request("GET", "/admin", alice, mk, pref))
	if resp.StatusCode != http.StatusForbidden || expired(resp, a.pref.Name()) || set(resp, marker) != nil {
		t.Errorf("alice refused with her own marker: %d %v", resp.StatusCode, resp.Header.Values("Set-Cookie"))
	}
}

// recordingWebhook stands in for webhook.Handler and records the cookies
// it was given.
type recordingWebhook struct{ cookies *[]string }

func (h recordingWebhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	for _, c := range r.Cookies() {
		*h.cookies = append(*h.cookies, c.Name)
	}
}
func (recordingWebhook) VerifiesSignatures() {}

// A webhook route neither reads nor resets the marker, whatever the request
// carries: a different person's marker, a bad one, or none.
func TestWebhookRouteLeavesTheMarkerAlone(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	var got []string
	a.rt.Handle("POST /hook", access.Webhook("a test sender"), recordingWebhook{&got})
	mk, pref := a.prefFor(t, alice)
	for name, cookies := range map[string][]*http.Cookie{
		"alice's marker": {mk, pref},
		"a bad marker":   {{Name: marker, Value: "garbage"}, pref},
		"no marker":      {pref},
	} {
		got = nil
		r := a.request("POST", "/hook", bob, cookies...)
		r.Header.Del("Origin")
		resp := a.do(r)
		if set(resp, marker) != nil || expired(resp, a.pref.Name()) {
			t.Errorf("%s: the webhook route touched the marker or the cookies: %v", name, resp.Header.Values("Set-Cookie"))
		}
		if len(got) != len(cookies) {
			t.Errorf("%s: the webhook handler saw %v; nothing was removed or added", name, got)
		}
	}
}
