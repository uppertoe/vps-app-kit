package tenanted_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// C3: a first signed-in visit writes the marker, with the attributes the
// contract names.
func TestMarkerWrittenWhenAbsent(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	resp := a.do(a.request("GET", "/home", alice))
	m := set(resp, marker)
	if resp.StatusCode != 200 || m == nil {
		t.Fatalf("a first visit: %d, marker %v", resp.StatusCode, m)
	}
	if !m.HttpOnly || !m.Secure || m.SameSite != http.SameSiteLaxMode || m.Path != "/" || m.Domain != "" {
		t.Errorf("the marker's attributes: %+v; want HttpOnly, Secure, SameSite=Lax, Path=/ and no Domain", m)
	}
	if strings.Contains(m.Value, "user") {
		t.Errorf("the marker holds more than the tenant and the person: %q", m.Value)
	}
}

// C3: an equal marker serves the request with no reset and no new marker
// needed; the person's own cookie is read.
func TestEqualMarkerServes(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	mk, pref := a.prefFor(t, alice)
	a.reset()
	resp := a.do(a.request("GET", "/home", alice, mk, pref))
	if resp.StatusCode != 200 || !a.s.ok || a.s.value != "set-by-"+alice.email+"|"+alice.tenant {
		t.Errorf("the same person was not served their own cookie: %d %+v", resp.StatusCode, a.s)
	}
	if expired(resp, a.pref.Name()) {
		t.Error("an equal marker expired the person's cookie")
	}
}

// checkHidden fails unless the handler saw no pref cookie by any route:
// Read, r.Cookies(), r.Cookie and the raw Cookie header.
func checkHidden(t *testing.T, a *app, what string) {
	t.Helper()
	if a.s.ok {
		t.Errorf("%s: the handler read %q from the old account's cookie", what, a.s.value)
	}
	for _, n := range a.s.names {
		if n == a.pref.Name() {
			t.Errorf("%s: r.Cookies() still holds %s", what, n)
		}
	}
	if a.s.prefErr == nil {
		t.Errorf("%s: r.Cookie(%s) still finds it", what, a.pref.Name())
	}
	if strings.Contains(a.s.rawCookie, a.pref.Name()+"=") {
		t.Errorf("%s: the Cookie header still holds it: %q", what, a.s.rawCookie)
	}
}

// C3: a different marker on a GET (or HEAD) serves the new person with no
// device state, expires every device cookie, and writes a fresh marker that
// then counts as equal.
func TestDifferentMarkerOnRead(t *testing.T) {
	for _, c := range []struct {
		name   string
		next   person
		method string
	}{
		{"another person, GET", bob, "GET"},
		{"the same address in another workspace, GET", aliceInWB, "GET"},
		{"another person, HEAD", bob, "HEAD"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newApp(t, "notes", origin, secret, signedid.Generate())
			mk, pref := a.prefFor(t, alice)
			a.reset()
			resp := a.do(a.request(c.method, "/home", c.next, mk, pref))
			if resp.StatusCode != 200 {
				t.Fatalf("%s as the new person answered %d, want 200", c.method, resp.StatusCode)
			}
			if a.s.ran != 1 {
				t.Errorf("the handler ran %d times", a.s.ran)
			}
			checkHidden(t, a, c.name)
			if !expired(resp, a.pref.Name()) {
				t.Errorf("the old account's cookie was not expired: %v", resp.Header.Values("Set-Cookie"))
			}
			fresh := set(resp, marker)
			if fresh == nil || fresh.Value == "" || fresh.Value == mk.Value || fresh.MaxAge < 0 {
				t.Fatalf("no fresh marker: %v", fresh)
			}
			a.reset()
			resp = a.do(a.request("GET", "/home", c.next, fresh))
			if resp.StatusCode != 200 || expired(resp, a.pref.Name()) {
				t.Errorf("the fresh marker did not count as equal: %d %v", resp.StatusCode, resp.Header.Values("Set-Cookie"))
			}
		})
	}
}

// wantSafeRefusal checks C3 (e): no handler, 303 to /, no-store, cookies
// expired, a fresh marker.
func wantSafeRefusal(t *testing.T, a *app, resp *http.Response, what string, old *http.Cookie) {
	t.Helper()
	if a.s.ran != 0 {
		t.Errorf("%s: the handler ran", what)
	}
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Errorf("%s: %d to %q, want 303 to /", what, resp.StatusCode, resp.Header.Get("Location"))
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Errorf("%s: Cache-Control %q, want no-store", what, resp.Header.Get("Cache-Control"))
	}
	if !expired(resp, a.pref.Name()) {
		t.Errorf("%s: the device cookie was not expired", what)
	}
	if m := set(resp, marker); m == nil || m.Value == "" || (old != nil && m.Value == old.Value) {
		t.Errorf("%s: no fresh marker: %v", what, m)
	}
}

// C3: a different marker on a write runs no handler.
func TestDifferentMarkerOnWrite(t *testing.T) {
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, next := range []person{bob, aliceInWB} {
			t.Run(method+" "+next.email+" "+next.tenant, func(t *testing.T) {
				a := newApp(t, "notes", origin, secret, signedid.Generate())
				mk, pref := a.prefFor(t, alice)
				a.reset()
				wantSafeRefusal(t, a, a.do(a.request(method, "/save", next, mk, pref)), method, mk)
			})
		}
	}
}

// An unsafe method stays unsafe whatever override header or field it
// carries.
func TestMethodOverrideDoesNotMakeAWriteSafe(t *testing.T) {
	for name, edit := range map[string]func(r *http.Request){
		"X-HTTP-Method-Override: GET": func(r *http.Request) { r.Header.Set("X-HTTP-Method-Override", "GET") },
		"X-Method-Override: HEAD":     func(r *http.Request) { r.Header.Set("X-Method-Override", "HEAD") },
		"X-HTTP-Method: GET":          func(r *http.Request) { r.Header.Set("X-HTTP-Method", "GET") },
		"_method=GET in the query":    func(r *http.Request) { r.URL.RawQuery = "_method=GET" },
		"_method=GET in the form": func(r *http.Request) {
			r.Body = http.NoBody
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Body = nopCloser{strings.NewReader(url.Values{"_method": {"GET"}}.Encode())}
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t, "notes", origin, secret, signedid.Generate())
			mk, pref := a.prefFor(t, alice)
			a.reset()
			r := a.request("POST", "/save", bob, mk, pref)
			edit(r)
			wantSafeRefusal(t, a, a.do(r), name, mk)
		})
	}
}

type nopCloser struct{ *strings.Reader }

func (nopCloser) Close() error { return nil }

// C3: an invalid marker counts as different.
func TestInvalidMarkerCountsAsDifferent(t *testing.T) {
	k := signedid.Generate()
	a := newApp(t, "notes", origin, secret, k)
	mk, pref := a.prefFor(t, alice)
	flip := func(s string) string {
		b := []byte(s)
		i := len(b) - 2
		if b[i] == 'A' {
			b[i] = 'B'
		} else {
			b[i] = 'A'
		}
		return string(b)
	}
	// The same person's marker from another app on the same registrable
	// domain, whose Jar even shares the secret.
	other := newApp(t, "beta", "https://beta.example.org", secret, k)
	otherMk := other.visit(t, alice)
	cases := map[string]string{
		"garbage":                     "not-a-marker",
		"empty":                       "",
		"a flipped MAC":               flip(mk.Value),
		"truncated":                   mk.Value[:len(mk.Value)/2],
		"another cookie's value":      pref.Value,
		"another app's marker":        otherMk.Value,
		"the marker twice joined":     mk.Value + "." + mk.Value,
		"percent-encoded":             url.QueryEscape(mk.Value) + "%00",
		"a marker with a newer stamp": strings.Replace(mk.Value, "1.", "1.9", 1),
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			a.reset()
			wantSafeRefusal(t, a, a.do(a.request("POST", "/save", alice, &http.Cookie{Name: marker, Value: v}, pref)), name, nil)
		})
	}
	// Two marker cookies at once, one bad and one good, are not resolved in
	// the request's favour: a sibling could plant the bad one first.
	a.reset()
	r := a.request("POST", "/save", alice, pref)
	r.Header.Add("Cookie", marker+"=garbage")
	r.Header.Add("Cookie", marker+"="+mk.Value)
	wantSafeRefusal(t, a, a.do(r), "two marker cookies", nil)
}

// C3: the second lock. A device cookie sealed for one person reads as
// absent for another, even with no marker at all, and is cleared.
func TestCookieSealedToItsPerson(t *testing.T) {
	for _, next := range []person{bob, aliceInWB} {
		t.Run(next.email+" "+next.tenant, func(t *testing.T) {
			a := newApp(t, "notes", origin, secret, signedid.Generate())
			_, pref := a.prefFor(t, alice)
			a.reset()
			resp := a.do(a.request("GET", "/home", next, pref)) // no marker: absent counts as equal
			if resp.StatusCode != 200 {
				t.Fatalf("%d", resp.StatusCode)
			}
			if a.s.ok {
				t.Errorf("%v read %q, sealed for %v", next, a.s.value, alice)
			}
			if !expired(resp, a.pref.Name()) {
				t.Errorf("the cookie sealed for another person was not cleared")
			}
		})
	}
}

// C3: a cookie written on a public route seals no person, reads back only on
// public routes, and is refused on a gated one; a cookie sealed for a
// person reads as absent on a public route.
func TestPublicSealedCookie(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	resp := a.do(a.request("GET", "/open?write=1", person{}))
	pub := set(resp, a.pref.Name())
	if pub == nil {
		t.Fatal("the public route wrote no cookie")
	}
	a.reset()
	a.do(a.request("GET", "/open", person{}, pub))
	if !a.s.ok || a.s.value != "set-on-public" {
		t.Errorf("a public cookie did not read back on a public route: %+v", a.s)
	}
	a.reset()
	mk := a.visit(t, alice)
	a.reset()
	a.do(a.request("GET", "/home", alice, mk, pub))
	if a.s.ok {
		t.Errorf("a cookie sealed with no person was read on a gated route as %v", alice)
	}
	_, mine := a.prefFor(t, alice)
	a.reset()
	a.do(a.request("GET", "/open", person{}, mine))
	if a.s.ok {
		t.Errorf("a cookie sealed for %v was read on a public route", alice)
	}
}

// C3: public routes neither read nor reset the marker.
func TestPublicRouteLeavesTheMarkerAlone(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	mk, pref := a.prefFor(t, alice)
	for _, m := range []*http.Cookie{mk, {Name: marker, Value: "garbage"}} {
		resp := a.do(a.request("GET", "/open", person{}, m, pref))
		if resp.StatusCode != 200 {
			t.Errorf("the public route answered %d", resp.StatusCode)
		}
		if set(resp, marker) != nil || expired(resp, a.pref.Name()) {
			t.Errorf("the public route touched the marker or reset cookies: %v", resp.Header.Values("Set-Cookie"))
		}
	}
}

// Requests racing across a switch never serve one person's cookie to the
// other, whatever order they are answered in.
func TestRaceAcrossASwitch(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	mk, pref := a.prefFor(t, alice)
	a.reset()
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := alice
			if i%2 == 1 {
				p = bob
				if i%4 == 3 {
					p = aliceInWB
				}
			}
			a.do(a.request("GET", "/home", p, mk, pref))
		}(i)
	}
	wg.Wait()
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	for who, vs := range a.s.perEmail {
		for _, v := range vs {
			if v != "set-by-"+who {
				t.Errorf("%s was served %q", who, v)
			}
		}
	}
	if len(a.s.perEmail[alice.email+"|"+alice.tenant]) == 0 {
		t.Error("alice never read her own cookie in the race")
	}
}

// C3: a cookie written before the release, in the old sealed format, reads
// as absent once on an app with workspaces.
func TestPreReleaseCookieReadsAsAbsent(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	mk := a.visit(t, alice)
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("vps-app-kit device cookie v1"))
	body := "1." + strconv.FormatInt(time.Now().Unix(), 10) + "." + base64.RawURLEncoding.EncodeToString([]byte(`"old"`))
	m := hmac.New(sha256.New, key.Sum(nil))
	m.Write([]byte(prefRaw))
	m.Write([]byte{0})
	m.Write([]byte(body))
	old := &http.Cookie{Name: a.pref.Name(), Value: body + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))}
	a.reset()
	a.do(a.request("GET", "/home", alice, mk, old))
	if a.s.ok {
		t.Errorf("a pre-release cookie was read as %q on an app with workspaces", a.s.value)
	}
}
