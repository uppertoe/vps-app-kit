// Package plain checks that an app without workspaces is unchanged by
// C1–C5: no marker, no claim read, network and card levels allowed, device
// cookies in their old format, and Members with an empty tenant.
package plain_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/device"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/testkit"
)

const origin = "https://notes.example.org"
const secret = "0123456789abcdef0123456789abcdef-plain"

func TestMain(m *testing.M) {
	if gateway.TenancyRequired() {
		panic("tenancy is required in the plain package")
	}
	os.Exit(m.Run())
}

func newRouter(t *testing.T, k signedid.Key) *router.Router {
	t.Helper()
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", Keys: gateway.KeySet{k.KID: k.Public()}})
	if err != nil {
		t.Fatal(err)
	}
	return router.New(router.Options{PublicOrigin: origin, App: "notes", Assertion: v})
}

func signed(k signedid.Key, method, path, email, claims string) *http.Request {
	r := httptest.NewRequest(method, origin+path, nil)
	r.Header.Set(gateway.HeaderEmail, email)
	r.Header.Set(gateway.HeaderUser, email)
	r.Header.Set(gateway.HeaderRoles, "user")
	r.Header.Set(gateway.HeaderAssertion, k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(claims)))
	return r
}

func claims(email, tenantPart string) string {
	now := time.Now().Unix()
	s := `{"iss":"https://auth.example.org","aud":"notes","sub":"` + email + `","roles":"user","reader":"person","iat":` + itoa(now) + `,"exp":` + itoa(now+60) + `,"jti":"x1"`
	if tenantPart != "" {
		s += `,"tenant":` + tenantPart
	}
	return s + "}"
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// C1: the snippet of an app without workspaces carries no tenant marker, and
// is byte for byte the snippet this kit made before C1 (testdata/golden.caddy).
func TestSnippetUnchanged(t *testing.T) {
	rt := newRouter(t, signedid.Generate())
	h := func(http.ResponseWriter, *http.Request) {}
	rt.HandleFunc("GET /notes", access.Role("user"), h)
	rt.HandleFunc("GET /desk", access.UserOrNetwork(), h)
	rt.HandleFunc("GET /admin", access.Role("admin"), h)
	rt.HandleFunc("GET /about", access.Public("the about page"), h)
	got, err := rt.Caddy(router.Site{Name: "notes", Host: "notes.{$DOMAIN}", Label: "Notes",
		Roles: []router.RoleDecl{{Name: "admin", Label: "Administrator"}}, CardPages: []router.CardPage{{Path: "/desk", Label: "Desk"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "scaffold-tenant") {
		t.Errorf("an app without workspaces carries the tenant marker:\n%s", got)
	}
	want, err := os.ReadFile("testdata/golden.caddy")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the snippet changed for an app without workspaces:\n--- got\n%s\n--- want\n%s", got, want)
	}
}

// C2: an app without workspaces never reads the tenant claim, whatever its
// shape, and still allows network and card levels.
func TestClaimIgnoredWithoutTenancy(t *testing.T) {
	k := signedid.Generate()
	rt := newRouter(t, k)
	ran := 0
	rt.HandleFunc("GET /home", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		ran++
		if id, _ := gateway.From(r.Context()); id.Tenant != "" {
			t.Errorf("an app without workspaces read the tenant %q", id.Tenant)
		}
	})
	rt.HandleFunc("GET /desk", access.UserOrNetwork(), func(http.ResponseWriter, *http.Request) {})
	rt.HandleFunc("GET /card", access.CardRole("emergency"), func(http.ResponseWriter, *http.Request) {})
	for _, tp := range []string{"", `null`, `""`, `123`, `true`, `[]`, `{}`, `"Ws-A"`, `"0100"`, `"ws-a"`} {
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, signed(k, "GET", "/home", "a@example.org", claims("a@example.org", tp)))
		if w.Code != 200 {
			t.Errorf("tenant claim %s: %d, want 200 on an app without workspaces", tp, w.Code)
		}
	}
	if ran != 10 {
		t.Errorf("the handler ran %d times, want 10", ran)
	}
}

// C3: an app without workspaces sets no marker and resets nothing when the
// person changes, and its device cookies keep the old sealed format.
func TestNoMarkerAndOldCookieFormat(t *testing.T) {
	k := signedid.Generate()
	jar, err := device.NewJar(secret, origin)
	if err != nil {
		t.Fatal(err)
	}
	pref := device.New[string](jar, "pref", time.Hour)
	rt := newRouter(t, k)
	var seen string
	var ok bool
	rt.HandleFunc("GET /home", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		seen, ok = pref.Read(w, r)
	})
	rt.HandleFunc("POST /save", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		_ = pref.Write(w, "dark")
	})
	w := httptest.NewRecorder()
	req := signed(k, "POST", "/save", "a@example.org", claims("a@example.org", ""))
	req.Header.Set("Origin", origin)
	rt.ServeHTTP(w, req)
	var value string
	for _, c := range w.Result().Cookies() {
		if strings.Contains(c.Name, "kit_ws") {
			t.Errorf("an app without workspaces set the marker %s", c.Name)
		}
		if c.Name == pref.Name() {
			value = c.Value
		}
	}
	if value == "" {
		t.Fatalf("the cookie was not written: %v", w.Result().Header)
	}
	// The format is "1.<unix>.<b64 json>.<b64 mac>", the MAC over the
	// cookie's name, a zero byte and the body, keyed by HMAC(secret, the
	// kit's label), exactly as before.
	i := strings.LastIndexByte(value, '.')
	body, sig := value[:i], value[i+1:]
	key := hmac.New(sha256.New, []byte(secret))
	key.Write([]byte("vps-app-kit device cookie v1"))
	m := hmac.New(sha256.New, key.Sum(nil))
	m.Write([]byte("pref"))
	m.Write([]byte{0})
	m.Write([]byte(body))
	if base64.RawURLEncoding.EncodeToString(m.Sum(nil)) != sig || !strings.HasPrefix(body, "1.") || strings.Count(body, ".") != 2 {
		t.Errorf("the device cookie's sealed format changed for an app without workspaces: %q", value)
	}
	if js, _ := base64.RawURLEncoding.DecodeString(body[strings.LastIndexByte(body, '.')+1:]); string(js) != `"dark"` {
		t.Errorf("the sealed value is %q, want the JSON alone", js)
	}
	// Another person on the same device reads the cookie as before.
	r := signed(k, "GET", "/home", "b@example.org", claims("b@example.org", ""))
	r.AddCookie(&http.Cookie{Name: pref.Name(), Value: value})
	w = httptest.NewRecorder()
	rt.ServeHTTP(w, r)
	if !ok || seen != "dark" {
		t.Errorf("another person on an app without workspaces read %q, %v; want dark, true as before", seen, ok)
	}
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 || strings.Contains(c.Name, "kit_ws") {
			t.Errorf("an app without workspaces reset or marked: %v", c)
		}
	}
}

// C2: the matrix of an app without workspaces may still allow a network or
// a card.
func TestMatrixNetworkAllowedWithoutTenancy(t *testing.T) {
	src := "| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|\n| Desk `desk.read` | yes | yes | yes | no | yes | yes |\n"
	if _, err := testkit.ParseMatrix(src); err != nil {
		t.Errorf("a matrix without workspaces that allows a network was refused: %v", err)
	}
}
