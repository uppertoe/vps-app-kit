package tenanted_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/device"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/testkit"
)

const tenantMarker = "# scaffold-tenant -- signs the workspace in the identity note"

// C1: the snippet carries the marker once, among the other markers before
// the site block, with no brace in it.
func TestSnippetCarriesTheTenantMarker(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	got, err := a.rt.Caddy(router.Site{Name: "notes", Host: "notes.{$DOMAIN}", Label: "Notes"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got, "\n")
	at, site := -1, -1
	for i, l := range lines {
		if l == tenantMarker {
			if at >= 0 {
				t.Errorf("the marker appears twice")
			}
			at = i
		}
		if strings.Contains(l, "scaffold-tenant") && l != tenantMarker {
			t.Errorf("a line names the tenant marker in another form: %q", l)
		}
		if site < 0 && strings.HasSuffix(l, " {") && !strings.HasPrefix(l, "#") {
			site = i
		}
	}
	if at < 0 {
		t.Fatalf("no line %q in the snippet:\n%s", tenantMarker, got)
	}
	if site >= 0 && at > site {
		t.Errorf("the marker sits inside the site block, not with the other markers")
	}
	if strings.ContainsAny(tenantMarker, "{}") {
		t.Error("the marker holds a brace")
	}
}

// mintRaw signs claims as given, so that a claim may take any JSON shape.
func mintRaw(k signedid.Key, claims string) string {
	return k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(claims))
}

func rawClaims(app, email, tenantPart string) string {
	now := time.Now().Unix()
	s := fmt.Sprintf(`{"iss":"https://auth.example.org","aud":%q,"sub":%q,"roles":"user","reader":"person","iat":%s,"exp":%s,"jti":"x1"`,
		app, email, strconv.FormatInt(now, 10), strconv.FormatInt(now+60, 10))
	if tenantPart != "-" {
		s += `,"tenant":` + tenantPart
	}
	return s + "}"
}

// C2: every bad shape of the tenant claim is refused with 401 before any
// handler runs, and Report records each refusal once, without the value.
func TestBadTenantClaimsRefused(t *testing.T) {
	const canary = "Zzcanary"
	for _, tp := range []string{
		"-", // absent
		`null`, `""`, `123`, `0`, `true`, `[]`, `["ws-a"]`, `{}`, `{"t":"ws-a"}`,
		`"` + canary + `"`, `"0100"`, `"ws a"`, `"ws-a\u0000"`, `"` + strings.Repeat("a", 65) + `"`, `" ws-a"`,
	} {
		t.Run(tp, func(t *testing.T) {
			k := signedid.Generate()
			a := newApp(t, "notes", origin, secret, k)
			r := a.request("GET", "/home", person{})
			r.Header.Set(gateway.HeaderEmail, alice.email)
			r.Header.Set(gateway.HeaderUser, alice.email)
			r.Header.Set(gateway.HeaderRoles, "user")
			r.Header.Set(gateway.HeaderAssertion, mintRaw(k, rawClaims("notes", alice.email, tp)))
			resp := a.do(r)
			if resp.StatusCode != 401 {
				t.Errorf("tenant claim %s answered %d, want 401", tp, resp.StatusCode)
			}
			if a.s.ran != 0 {
				t.Errorf("the handler ran for tenant claim %s", tp)
			}
			if set(resp, marker) != nil {
				t.Errorf("a refused request was given a marker")
			}
			logged := strings.Count(a.log.String(), "\n")
			if logged != 1 {
				t.Errorf("the refusal was logged %d times, want once:\n%s", logged, a.log)
			}
			if strings.Contains(a.log.String(), canary) || (tp != "-" && len(tp) > 6 && strings.Contains(a.log.String(), strings.Trim(tp, `"`))) {
				t.Errorf("the log holds the claim's value:\n%s", a.log)
			}
		})
	}
	// A valid claim is served.
	k := signedid.Generate()
	a := newApp(t, "notes", origin, secret, k)
	r := a.request("GET", "/home", person{})
	r.Header.Set(gateway.HeaderEmail, alice.email)
	r.Header.Set(gateway.HeaderUser, alice.email)
	r.Header.Set(gateway.HeaderRoles, "user")
	r.Header.Set(gateway.HeaderAssertion, mintRaw(k, rawClaims("notes", alice.email, `"ws-a"`)))
	if resp := a.do(r); resp.StatusCode != 200 {
		t.Errorf("a valid tenant claim answered %d", resp.StatusCode)
	}
}

func panics(f func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f()
	return ""
}

// webhookHandler stands in for webhook.Handler at registration.
type webhookHandler struct{}

func (webhookHandler) ServeHTTP(http.ResponseWriter, *http.Request) {}
func (webhookHandler) VerifiesSignatures()                          {}

// C2: network and card levels are refused at registration, saying that an
// app with workspaces admits only signed-in members of a workspace. Public
// and webhook routes stay allowed.
func TestNetworkAndCardLevelsRefused(t *testing.T) {
	a := newApp(t, "notes", origin, secret, signedid.Generate())
	h := func(http.ResponseWriter, *http.Request) {}
	for name, l := range map[string]access.Level{"UserOrNetwork": access.UserOrNetwork(), "CardRole": access.CardRole("emergency")} {
		msg := panics(func() { a.rt.HandleFunc("GET /x-"+strings.ToLower(name), l, h) })
		if msg == "" {
			t.Errorf("%s was registered on an app with workspaces", name)
		} else if !strings.Contains(strings.ToLower(msg), "workspace") {
			t.Errorf("the refusal of %s does not say why: %s", name, msg)
		}
	}
	if msg := panics(func() { a.rt.HandleFunc("GET /about", access.Public("the about page"), h) }); msg != "" {
		t.Errorf("a public route was refused: %s", msg)
	}
	if msg := panics(func() { a.rt.Handle("POST /hook", access.Webhook("a test sender"), webhookHandler{}) }); msg != "" {
		t.Errorf("a webhook route was refused: %s", msg)
	}
	// A card page in the snippet is refused as well.
	if _, err := a.rt.Caddy(router.Site{Name: "notes", Host: "notes.{$DOMAIN}", CardPages: []router.CardPage{{Path: "/home", Label: "Home"}}}); err == nil {
		t.Error("the snippet of an app with workspaces offered a card page")
	}
}

// C3: a tenanted app must give the router its Jar.
func TestRouterNeedsTheJar(t *testing.T) {
	k := signedid.Generate()
	msg := panics(func() {
		router.New(router.Options{PublicOrigin: origin, App: "notes", Assertion: newVerifier(t, "notes", k, &bytes.Buffer{})})
	})
	if msg == "" {
		t.Error("a tenanted app started without a device Jar")
	}
}

const tenantedManifest = `name: notes
title: Notes
subdomain: notes
data_class: personal
roles:
  - name: admin
    label: Administrator
%s
tenancy:
  label: Workspace
records:
  - table: notes
    label: Notes
    owner: author_email
    tenant: workspace
    read: private
    change: private
`

// C2: card roles and card pages are refused at start, by the manifest or
// by ownership.New.
func TestCardRolesAndPagesRefusedAtStart(t *testing.T) {
	for name, extra := range map[string]string{
		"card role": "  - name: emergency\n    label: Emergency\n    card: true",
		"card page": "card_pages:\n  - path: /home\n    label: Home",
	} {
		t.Run(name, func(t *testing.T) {
			m, err := manifest.Parse([]byte(fmt.Sprintf(tenantedManifest, extra)))
			if err != nil {
				if !strings.Contains(strings.ToLower(err.Error()), "workspace") {
					t.Errorf("refused without saying why: %v", err)
				}
				return
			}
			t.Setenv(ownership.SettingTenant, "true")
			t.Setenv(gateway.EnvAssertion, "enforce")
			db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT)`); err != nil {
				t.Fatal(err)
			}
			if _, err := ownership.New(context.Background(), db, m); err == nil {
				t.Errorf("an app with workspaces and a %s started", name)
			} else if !strings.Contains(strings.ToLower(err.Error()), "workspace") {
				t.Errorf("refused without saying why: %v", err)
			}
		})
	}
}

// C2: the matrix of an app with workspaces (it has an Another tenant
// column) refuses a Network or Break-glass card cell other than no.
func TestMatrixRefusesNetworkAndCardCells(t *testing.T) {
	const head = "| Action | Owner | Another person | Administrator | Another tenant | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|---|\n"
	for _, row := range []string{
		"| Notes `note.list` | own | own | yes | no | no | yes | no |\n",
		"| Notes `note.list` | own | own | yes | no | no | no | yes |\n",
		"| Notes `note.list` | own | own | yes | no | no | own | no |\n",
	} {
		if _, err := testkit.ParseMatrix(head + row); err == nil {
			t.Errorf("a tenanted matrix allowed a network or a card: %s", row)
		}
	}
	if _, err := testkit.ParseMatrix(head + "| Notes `note.list` | own | own | yes | no | no | no | no |\n"); err != nil {
		t.Errorf("a good tenanted matrix was refused: %v", err)
	}
}

// C2: a device cookie is no sign-in, and nothing here changes that; the
// Jar still refuses kit_ names, so an app cannot shadow the marker.
func TestAppCannotNameAKitCookie(t *testing.T) {
	jar, err := device.NewJar(secret, origin)
	if err != nil {
		t.Fatal(err)
	}
	if msg := panics(func() { device.New[string](jar, "kit_ws", time.Hour) }); msg == "" {
		t.Error("an app made a cookie named kit_ws")
	}
}
