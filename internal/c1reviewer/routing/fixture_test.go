// target: internal/c1reviewer/routing (a new directory; package routing_test)
//
// Reviewer tests for C1: where the router takes the team from. They live
// in a package of their own because the kit may keep "this app declares
// teams" as process-wide state once ownership.New has loaded a teams
// manifest; the plain-app invariants run in internal/c1reviewer/plain, a
// separate binary that never loads one.
//
// enableTeams is the one place that turns teams on. The design note
// says the router reads the claim only for an app that declares teams but
// not how the router learns it; if the implementation takes a router
// option instead, set it in newRouter and leave the tests alone.
package routing_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"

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
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/internal/teamfiles"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
	"github.com/uppertoe/vps-app-kit/webhook"
	"testing/fstest"
)

const (
	app    = "teamdemo"
	origin = "https://teamdemo.example.org"
)

const teamsYAML = `name: teamdemo
title: Team demo
subdomain: teamdemo
data_class: personal
teams:
  label: Team
records:
  - table: requests
    label: Requests
    owner: author_email
    read: private
    change: private
`

const teamsSchema = `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);`

// enableTeams loads the teams manifest through ownership.New, as an app
// does at start-up, and returns the policy and its database.
func enableTeams(t *testing.T) (*ownership.Policy, *teamstore.Store) {
	t.Helper()
	t.Setenv(ownership.SettingTeam, "true")
	t.Setenv(gateway.EnvAssertion, "enforce")
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: fstest.MapFS{"0001_requests.sql": {Data: []byte(teamsSchema)}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close(); teamfiles.Clear() })
	m, err := manifest.Parse([]byte(teamsYAML))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ownership.NewWithStore(context.Background(), db, st, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, st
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
	return router.New(router.Options{PublicOrigin: origin, App: app, Assertion: v, Log: log})
}

// echo answers with the identity's team and whatever Remote-Tenant the
// handler can still see.
func echo(w http.ResponseWriter, r *http.Request) {
	id, ok := gateway.From(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": ok, "team": id.Team, "email": id.Email,
		"header": r.Header.Values(gateway.HeaderTenant),
	})
}

type seen struct {
	OK     bool     `json:"ok"`
	Team   string   `json:"team"`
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

// claims builds the gateway's claims for sub with the team member given
// as raw JSON; "" leaves the member out.
func claims(sub, roles, rawTeam string, now time.Time) []byte {
	c := signedid.NewClaims(app, sub, roles, signedid.ReaderFor(sub), now)
	b, _ := json.Marshal(c)
	if rawTeam == "" {
		return b
	}
	return append(b[:len(b)-1], []byte(`,"team":`+rawTeam+`}`)...)
}

func mint(k signedid.Key, body []byte) string {
	return k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, body)
}

// signed builds a gated request for sub whose assertion carries rawTeam.
func signed(k signedid.Key, method, path, sub, roles, rawTeam string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set(gateway.HeaderUser, sub)
	r.Header.Set(gateway.HeaderEmail, sub)
	r.Header.Set(gateway.HeaderRoles, roles)
	r.Header.Set(gateway.HeaderAssertion, mint(k, claims(sub, roles, rawTeam, time.Now())))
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
