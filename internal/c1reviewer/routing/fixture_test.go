// target: internal/c1reviewer/routing (a new directory; package routing_test)
//
// Reviewer tests for C1: where the router takes the tenant from. They live
// in a package of their own because the kit may keep "this app declares
// tenancy" as process-wide state once ownership.New has loaded a tenancy
// manifest; the plain-app invariants run in internal/c1reviewer/plain, a
// separate binary that never loads one.
//
// enableTenancy is the one place that turns tenancy on. The design note
// says the router reads the claim only for an app that declares tenancy but
// not how the router learns it; if the implementation takes a router
// option instead, set it in newRouter and leave the tests alone.
package routing_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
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
	"github.com/uppertoe/vps-app-kit/webhook"
)

const (
	app    = "tenantdemo"
	origin = "https://tenantdemo.example.org"
)

const tenancyYAML = `name: tenantdemo
title: Tenant demo
subdomain: tenantdemo
data_class: personal
tenancy:
  label: Workspace
records:
  - table: requests
    label: Requests
    owner: author_email
    tenant: workspace
    read: private
    change: private
`

const tenancySchema = `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL);`

// enableTenancy loads the tenancy manifest through ownership.New, as an app
// does at start-up, and returns the policy and its database.
func enableTenancy(t *testing.T) (*ownership.Policy, *sql.DB) {
	t.Helper()
	t.Setenv(ownership.SettingTenant, "true")
	t.Setenv(gateway.EnvAssertion, "enforce")
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(tenancySchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(tenancyYAML))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ownership.New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// newRouter builds the app's router with a verifier in mode, trusting k.
func newRouter(t *testing.T, mode gateway.AssertionMode, k signedid.Key, log *slog.Logger) *router.Router {
	t.Helper()
	if log == nil {
		log = quiet()
	}
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: mode, App: app, Keys: gateway.KeySet{k.KID: k.Public()}, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	// An app with workspaces gives the router its device Jar (workspaces C3).
	jar, err := device.NewJar("0123456789abcdef0123456789abcdef-c1reviewer", origin)
	if err != nil {
		t.Fatal(err)
	}
	return router.New(router.Options{PublicOrigin: origin, App: app, Assertion: v, Log: log, Jar: jar})
}

// echo answers with the identity's tenant and whatever Remote-Tenant the
// handler can still see.
func echo(w http.ResponseWriter, r *http.Request) {
	id, ok := gateway.From(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": ok, "tenant": id.Tenant, "email": id.Email,
		"header": r.Header.Values(gateway.HeaderTenant),
	})
}

type seen struct {
	OK     bool     `json:"ok"`
	Tenant string   `json:"tenant"`
	Email  string   `json:"email"`
	Header []string `json:"header"`
}

func decode(t *testing.T, w *httptest.ResponseRecorder) seen {
	t.Helper()
	var s seen
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return s
}

// claims builds the gateway's claims for sub with the tenant member given
// as raw JSON; "" leaves the member out.
func claims(sub, roles, rawTenant string, now time.Time) []byte {
	c := signedid.NewClaims(app, sub, roles, signedid.ReaderFor(sub), now)
	b, _ := json.Marshal(c)
	if rawTenant == "" {
		return b
	}
	return append(b[:len(b)-1], []byte(`,"tenant":`+rawTenant+`}`)...)
}

func mint(k signedid.Key, body []byte) string {
	return k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, body)
}

// signed builds a gated request for sub whose assertion carries rawTenant.
func signed(k signedid.Key, method, path, sub, roles, rawTenant string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set(gateway.HeaderUser, sub)
	r.Header.Set(gateway.HeaderEmail, sub)
	r.Header.Set(gateway.HeaderRoles, roles)
	r.Header.Set(gateway.HeaderAssertion, mint(k, claims(sub, roles, rawTenant, time.Now())))
	return r
}

func serve(rt *router.Router, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, r)
	return w
}

func registerEcho(rt *router.Router) {
	rt.HandleFunc("GET /mine", access.Role("user"), echo)
	rt.HandleFunc("GET /{$}", access.Public("home"), echo)
	rt.Handle("POST /hooks/delivery", access.Webhook("reviewer test delivery"),
		webhook.Handler(webhook.NewGitHub(hookKey), &memReplay{}, webhook.Options{}, func(w http.ResponseWriter, r *http.Request, _ []byte) { echo(w, r) }))
}

var hookKey = []byte("0123456789abcdef0123456789abcdef")

// memReplay is an in-memory webhook.Replay.
type memReplay struct{ done map[string]bool }

func (m *memReplay) Claim(_ context.Context, id string, _ time.Duration) (webhook.Claim, error) {
	if m.done[id] {
		return webhook.Done, nil
	}
	return webhook.Claimed, nil
}

func (m *memReplay) Complete(_ context.Context, id string, _ time.Time) error {
	if m.done == nil {
		m.done = map[string]bool{}
	}
	m.done[id] = true
	return nil
}

func (m *memReplay) Release(context.Context, string) error { return nil }

var deliveries atomic.Int64

// signGitHub signs an empty delivery as GitHub would, with a fresh ID.
func signGitHub(r *http.Request) {
	mac := hmac.New(sha256.New, hookKey)
	r.Header.Set("X-GitHub-Delivery", fmt.Sprint("d", deliveries.Add(1)))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
}
