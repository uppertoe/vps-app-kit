package device

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const secret = "0123456789abcdef0123456789abcdef0123456789abcdef"

func jarAt(t *testing.T, origin string, now time.Time) *Jar {
	t.Helper()
	j, err := NewJar(secret, origin)
	if err != nil {
		t.Fatal(err)
	}
	j.now = func() time.Time { return now }
	return j
}

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// send returns a request carrying the Set-Cookie values of w as cookies.
func send(w *httptest.ResponseRecorder) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge >= 0 {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	return r
}

type joined struct {
	Orders   map[string]string `json:"o"`
	Location *string           `json:"l"`
	Selves   map[string]string `json:"s"`
}

func TestRoundTripAndAttributes(t *testing.T) {
	j := jarAt(t, "https://caffeine.example.org", t0)
	c := New[string](j, "coffee_id", 365*24*time.Hour)
	w := httptest.NewRecorder()
	if err := c.Write(w, "Ab3_xyz"); err != nil {
		t.Fatal(err)
	}
	set := w.Result().Cookies()[0]
	if set.Name != "__Host-coffee_id" || !set.Secure || !set.HttpOnly || set.SameSite != http.SameSiteLaxMode || set.Path != "/" || set.Domain != "" {
		t.Fatalf("attributes: %+v", set)
	}
	if set.MaxAge != 365*24*3600 {
		t.Fatalf("max age %d", set.MaxAge)
	}
	got, ok := c.Read(nil, send(w))
	if !ok || got != "Ab3_xyz" {
		t.Fatalf("read %q %v", got, ok)
	}
}

func TestPlainHTTPHasNoPrefix(t *testing.T) {
	c := New[int](jarAt(t, "http://127.0.0.1:8080", t0), "n", time.Hour)
	w := httptest.NewRecorder()
	_ = c.Write(w, 7)
	set := w.Result().Cookies()[0]
	if set.Name != "n" || set.Secure {
		t.Fatalf("a local http build must not use __Host- or Secure: %+v", set)
	}
}

func TestRefusals(t *testing.T) {
	j := jarAt(t, "https://a.example.org", t0)
	c := New[string](j, "who", 24*time.Hour)
	w := httptest.NewRecorder()
	_ = c.Write(w, "ann")
	good := w.Result().Cookies()[0].Value

	other, _ := NewJar(strings.Repeat("z", 40), "https://a.example.org")
	other.now = j.now
	w2 := httptest.NewRecorder()
	_ = New[string](other, "who", 24*time.Hour).Write(w2, "ann")

	w3 := httptest.NewRecorder()
	_ = New[string](j, "boss", 24*time.Hour).Write(w3, "ann")

	// The JSON part of the value, swapped for another person.
	parts := strings.Split(good, ".")
	parts[2] = b64.EncodeToString([]byte(`"bob"`))
	altered := strings.Join(parts, ".")

	cases := map[string]string{
		"altered value":           altered,
		"another secret":          w2.Result().Cookies()[0].Value,
		"signed for another name": w3.Result().Cookies()[0].Value,
		"unsigned":                `1.1764579600.ImFubiI`,
		"empty":                   "",
		"garbage":                 "....",
		"truncated signature":     good[:len(good)-2],
		"oversized":               strings.Repeat("a", MaxValue+1),
		"bad version":             "2" + good[1:],
	}
	for name, v := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: "__Host-who", Value: v})
		if got, ok := c.Read(nil, r); ok {
			t.Errorf("%s: accepted, read %q", name, got)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "who", Value: good})
	if _, ok := c.Read(nil, r); ok {
		t.Error("on https the cookie must be read only under its __Host- name")
	}
}

func TestExpiryAndRefresh(t *testing.T) {
	j := jarAt(t, "https://a.example.org", t0)
	c := New[string](j, "who", 10*24*time.Hour)
	w := httptest.NewRecorder()
	_ = c.Write(w, "ann")
	r := send(w)

	j.now = func() time.Time { return t0.Add(4 * 24 * time.Hour) }
	w = httptest.NewRecorder()
	if _, ok := c.Read(w, r); !ok || len(w.Result().Cookies()) != 0 {
		t.Fatal("a young cookie is read and not rewritten")
	}
	j.now = func() time.Time { return t0.Add(6 * 24 * time.Hour) }
	w = httptest.NewRecorder()
	if _, ok := c.Read(w, r); !ok || len(w.Result().Cookies()) != 1 {
		t.Fatal("a cookie past half its life is rewritten")
	}
	j.now = func() time.Time { return t0.Add(10 * 24 * time.Hour) }
	if _, ok := c.Read(nil, r); ok {
		t.Fatal("an expired cookie must be refused even if the browser still sends it")
	}
	j.now = func() time.Time { return t0.Add(-time.Hour) }
	if _, ok := c.Read(nil, r); ok {
		t.Fatal("a cookie issued in the future must be refused")
	}
}

func TestTooLarge(t *testing.T) {
	c := New[string](jarAt(t, "https://a.example.org", t0), "big", time.Hour)
	if err := c.Write(httptest.NewRecorder(), strings.Repeat("x", 4000)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestClear(t *testing.T) {
	c := New[string](jarAt(t, "https://a.example.org", t0), "who", time.Hour)
	w := httptest.NewRecorder()
	c.Clear(w)
	set := w.Result().Cookies()[0]
	if set.Name != "__Host-who" || set.MaxAge >= 0 {
		t.Fatalf("%+v", set)
	}
}

func TestSetupMistakes(t *testing.T) {
	for _, s := range []string{"short", "CHANGE_ME" + strings.Repeat("x", 30)} {
		if _, err := NewJar(s, "https://a.example.org"); err == nil {
			t.Errorf("secret %q accepted", s)
		}
	}
	if _, err := NewJar(secret, "https://a.example.org/path"); err == nil {
		t.Error("an origin with a path was accepted")
	}
	j := jarAt(t, "https://a.example.org", t0)
	bad := map[string]func(){
		"upper case": func() { New[string](j, "Who", time.Hour) },
		"dash":       func() { New[string](j, "a-b", time.Hour) },
		"kit prefix": func() { New[string](j, "kit_dev_identity", time.Hour) },
		"gateway":    func() { New[string](j, "vps_auth_session", time.Hour) },
		"too short":  func() { New[string](j, "a", time.Second) },
		"too long":   func() { New[string](j, "a", 500*24*time.Hour) },
		"no jar":     func() { New[string](nil, "a", time.Hour) },
		"legacy clash": func() {
			New[string](jarAt(t, "http://127.0.0.1:8080", t0), "a", time.Hour, AcceptItsDangerous("a", secret, "x"))
		},
		"legacy secret": func() { AcceptItsDangerous("a", "short", "x") },
	}
	for name, f := range bad {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected a panic")
				}
			}()
			f()
		})
	}
}

// Made with itsdangerous 2.2.0, as caffeination signs its cookies:
// URLSafeSerializer("test-secret-key-32-bytes-long-xx", salt=...).dumps(...).
const (
	pySecret   = "test-secret-key-32-bytes-long-xx"
	pyIdentity = "IkFiM194eXotMTJjaGFycyI.FF5F7FgivLI5Ban6lOHMnLn0how" // salt identity: "Ab3_xyz-12chars"
	pyJoin     = "eyJvIjp7IjE3OjIwMjYtMTEtMTlUMDg6MDA6MDAiOiJqbl9hYmMifSwibCI6IkxldmVsIDMgdGVhcm9vbSIsInMiOnt9fQ.RL4J4XOlHY2li3Ow9MyN-_syYL0"
	// Long enough that itsdangerous compressed it (the leading dot).
	pyJoinZ = ".eJyN0UsKAzEMA9C7aD0ptvOZJOeYK3TRUjrQbgpD7l4dQUYbwUMbXzgxL9gMi5bck4_D-jRjbh651IaJ5_l43z_JsMEl6ZQhyaDMksyURZKFskqyUjZJNspdkjtll2SnHJIcWBte7D_xuPzlY9f6AzJZeDE.oKr52Zx2a_JkUYMpxvffNF9wikg"
)

func legacyRequest(name, value string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: name, Value: value})
	return r
}

func TestItsDangerousIdentityMovesAcross(t *testing.T) {
	j := jarAt(t, "https://caffeine.example.org", t0)
	c := New[string](j, "who", 365*24*time.Hour, AcceptItsDangerous("coffee_id", pySecret, "identity"))
	w := httptest.NewRecorder()
	got, ok := c.Read(w, legacyRequest("coffee_id", pyIdentity))
	if !ok || got != "Ab3_xyz-12chars" {
		t.Fatalf("read %q %v", got, ok)
	}
	var wrote, expired bool
	for _, set := range w.Result().Cookies() {
		switch {
		case set.Name == "__Host-who" && set.MaxAge > 0:
			wrote = true
		case set.Name == "coffee_id" && set.MaxAge < 0:
			expired = true
		}
	}
	if !wrote || !expired {
		t.Fatalf("the value must be rewritten and the legacy cookie expired: %v", w.Result().Cookies())
	}
	// The next visit reads the kit's cookie.
	if got, ok := c.Read(nil, send(w)); !ok || got != "Ab3_xyz-12chars" {
		t.Fatalf("after moving: %q %v", got, ok)
	}
}

func TestItsDangerousStructs(t *testing.T) {
	j := jarAt(t, "https://caffeine.example.org", t0)
	c := New[joined](j, "joined", 8*24*time.Hour, AcceptItsDangerous("join", pySecret, "join"))
	got, ok := c.Read(nil, legacyRequest("join", pyJoin))
	if !ok || got.Orders["17:2026-11-19T08:00:00"] != "jn_abc" || got.Location == nil || *got.Location != "Level 3 tearoom" {
		t.Fatalf("plain: %+v %v", got, ok)
	}
	got, ok = c.Read(nil, legacyRequest("join", pyJoinZ))
	if !ok || len(got.Orders) != 10 || got.Orders["9:2026-11-19T08:00:00.123456"] != "joiner-9" {
		t.Fatalf("compressed: %+v %v", got, ok)
	}
}

func TestItsDangerousRefusals(t *testing.T) {
	j := jarAt(t, "https://caffeine.example.org", t0)
	wrongSalt := New[string](j, "who", time.Hour, AcceptItsDangerous("coffee_id", pySecret, "join"))
	if _, ok := wrongSalt.Read(nil, legacyRequest("coffee_id", pyIdentity)); ok {
		t.Error("a value signed with another salt was accepted")
	}
	wrongKey := New[string](j, "who", time.Hour, AcceptItsDangerous("coffee_id", strings.Repeat("q", 32), "identity"))
	if _, ok := wrongKey.Read(nil, legacyRequest("coffee_id", pyIdentity)); ok {
		t.Error("a value signed with another secret was accepted")
	}
	c := New[string](j, "who", time.Hour, AcceptItsDangerous("coffee_id", pySecret, "identity"))
	forged := b64.EncodeToString([]byte(`"someone-else"`)) + pyIdentity[strings.LastIndexByte(pyIdentity, '.'):]
	for name, v := range map[string]string{"forged payload": forged, "no signature": "IkFiM194eXotMTJjaGFycyI", "bad base64": "!!.!!"} {
		if _, ok := c.Read(nil, legacyRequest("coffee_id", v)); ok {
			t.Errorf("%s accepted", name)
		}
	}
	// A legacy value of the wrong shape for T is refused, not zeroed.
	n := New[int](j, "n", time.Hour, AcceptItsDangerous("coffee_id", pySecret, "identity"))
	if _, ok := n.Read(nil, legacyRequest("coffee_id", pyIdentity)); ok {
		t.Error("a string was read as an int")
	}
}

func TestKitCookieWinsOverLegacy(t *testing.T) {
	j := jarAt(t, "https://caffeine.example.org", t0)
	c := New[string](j, "who", time.Hour, AcceptItsDangerous("coffee_id", pySecret, "identity"))
	w := httptest.NewRecorder()
	_ = c.Write(w, "newer")
	r := send(w)
	r.AddCookie(&http.Cookie{Name: "coffee_id", Value: pyIdentity})
	if got, _ := c.Read(nil, r); got != "newer" {
		t.Fatalf("read %q", got)
	}
}
