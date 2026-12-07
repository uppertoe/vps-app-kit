// Package tenanted holds the reviewer's tests for an app with workspaces
// (C1–C3, C5, C6). TestMain records tenancy for the whole test binary, as
// ownership.New does for an app whose app.yaml declares it.
package tenanted_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/device"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/router"
)

func TestMain(m *testing.M) {
	gateway.RequireTenancy()
	os.Exit(m.Run())
}

const (
	origin  = "https://notes.example.org"
	secret  = "0123456789abcdef0123456789abcdef-tenanted"
	marker  = "__Host-kit_ws"
	prefRaw = "pref"
)

// person is who a request is signed for.
type person struct{ email, tenant string }

var (
	alice     = person{"alice@example.org", "ws-a"}
	bob       = person{"bob@example.org", "ws-a"}
	aliceInWB = person{"alice@example.org", "ws-b"} // the same address in another workspace
)

// seen is what the handlers saw, guarded for the race test.
type seen struct {
	mu        sync.Mutex
	ran       int
	value     string
	ok        bool
	names     []string            // r.Cookies() names in the handler
	rawCookie string              // the Cookie header in the handler
	prefErr   error               // r.Cookie(pref.Name()) in the handler
	perEmail  map[string][]string // by email|tenant
}

type app struct {
	rt   *router.Router
	jar  *device.Jar
	pref *device.Cookie[string]
	k    signedid.Key
	name string
	s    *seen
	log  *bytes.Buffer
}

func newVerifier(t *testing.T, name string, k signedid.Key, log *bytes.Buffer) *gateway.Verifier {
	t.Helper()
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: name, Keys: gateway.KeySet{k.KID: k.Public()},
		Log: slog.New(slog.NewJSONHandler(log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// newApp builds a tenanted app named name at appOrigin, whose device
// cookies are signed with sec. Its routes record what each handler saw.
func newApp(t *testing.T, name, appOrigin, sec string, k signedid.Key) *app {
	t.Helper()
	jar, err := device.NewJar(sec, appOrigin)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{jar: jar, k: k, name: name, s: &seen{perEmail: map[string][]string{}}, log: &bytes.Buffer{}}
	a.pref = device.New[string](jar, prefRaw, time.Hour)
	a.rt = router.New(router.Options{PublicOrigin: appOrigin, App: name, Assertion: newVerifier(t, name, k, a.log), Jar: jar})
	read := func(w http.ResponseWriter, r *http.Request) {
		v, ok := a.pref.Read(w, r)
		var names []string
		for _, c := range r.Cookies() {
			names = append(names, c.Name)
		}
		_, perr := r.Cookie(a.pref.Name())
		id, _ := gateway.From(r.Context())
		a.s.mu.Lock()
		a.s.ran++
		a.s.value, a.s.ok, a.s.names, a.s.rawCookie, a.s.prefErr = v, ok, names, r.Header.Get("Cookie"), perr
		if ok {
			a.s.perEmail[id.Email+"|"+id.Tenant] = append(a.s.perEmail[id.Email+"|"+id.Tenant], v)
		}
		a.s.mu.Unlock()
	}
	a.rt.HandleFunc("GET /home", access.Role("user"), read)
	write := func(w http.ResponseWriter, r *http.Request) {
		id, _ := gateway.From(r.Context())
		a.s.mu.Lock()
		a.s.ran++
		a.s.mu.Unlock()
		_ = a.pref.Write(w, "set-by-"+id.Email+"|"+id.Tenant)
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		a.rt.HandleFunc(m+" /save", access.Role("user"), write)
	}
	a.rt.HandleFunc("GET /open", access.Public("a page anyone may open"), func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("write") == "1" {
			_ = a.pref.Write(w, "set-on-public")
			return
		}
		read(w, r)
	})
	return a
}

func (a *app) reset() {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	a.s.ran, a.s.value, a.s.ok, a.s.names, a.s.rawCookie, a.s.prefErr = 0, "", false, nil, "", nil
}

// request builds a request to the app signed for p (nobody when p is
// zero), carrying cookies.
func (a *app) request(method, path string, p person, cookies ...*http.Cookie) *http.Request {
	r := httptest.NewRequest(method, a.origin()+path, nil)
	if method != "GET" && method != "HEAD" {
		r.Header.Set("Origin", a.origin())
	}
	if p.email != "" {
		r.Header.Set(gateway.HeaderEmail, p.email)
		r.Header.Set(gateway.HeaderUser, p.email)
		r.Header.Set(gateway.HeaderRoles, "user")
		c := signedid.NewClaims(a.name, p.email, "user", "person", time.Now())
		c.Tenant = p.tenant
		r.Header.Set(gateway.HeaderAssertion, a.k.Mint(c))
	}
	for _, c := range cookies {
		r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	return r
}

func (a *app) origin() string {
	if a.name == "notes" {
		return origin
	}
	return "https://" + a.name + ".example.org"
}

func (a *app) do(r *http.Request) *http.Response {
	w := httptest.NewRecorder()
	a.rt.ServeHTTP(w, r)
	return w.Result()
}

// set returns the response's Set-Cookie for name, or nil.
func set(resp *http.Response, name string) *http.Cookie {
	var out *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == name {
			out = c
		}
	}
	return out
}

func expired(resp *http.Response, name string) bool {
	c := set(resp, name)
	return c != nil && (c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(time.Now())))
}

// visit signs p in on the app and returns p's marker.
func (a *app) visit(t *testing.T, p person) *http.Cookie {
	t.Helper()
	resp := a.do(a.request("GET", "/home", p))
	m := set(resp, marker)
	if resp.StatusCode != 200 || m == nil || m.Value == "" {
		t.Fatalf("a first visit by %v: %d, marker %v", p, resp.StatusCode, m)
	}
	return m
}

// prefFor writes the pref cookie for p (with p's marker) and returns both.
func (a *app) prefFor(t *testing.T, p person) (mk, pref *http.Cookie) {
	t.Helper()
	mk = a.visit(t, p)
	resp := a.do(a.request("POST", "/save", p, mk))
	pref = set(resp, a.pref.Name())
	if pref == nil || pref.Value == "" {
		t.Fatalf("POST /save as %v wrote no %s: %d %v", p, a.pref.Name(), resp.StatusCode, resp.Header)
	}
	return mk, pref
}

type bytesBuffer = bytes.Buffer

func signedidKey() signedid.Key { return signedid.Generate() }
