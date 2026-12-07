// target: internal/c4reviewer/plain (package plain_test)
//
// Reviewer tests for C4 on an app WITHOUT tenancy. This binary never loads
// a tenancy manifest, so no process-wide tenancy state is set, and checks
// that such an app behaves as before: the lifecycle calls refuse, no
// listener starts whatever the environment says, and the router's only new
// rule is the /_kit/ reservation.
package plain_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/serve"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

var bg = context.Background()

const plainYAML = `name: plaindemo
title: Plain demo
subdomain: plaindemo
data_class: personal
records:
  - table: requests
    label: Requests
    owner: author_email
    read: private
    change: private
`

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func plain(t *testing.T) (*ownership.Policy, *sql.DB) {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// A column named like a tenant column, holding tenant-looking values:
	// the calls must not take the hint.
	if _, err := db.Exec(`CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL);
INSERT INTO requests(author_email, workspace, body) VALUES ('a@example.org', 'ws-a', 'one'), ('b@example.org', NULL, 'two');`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(plainYAML))
	if err != nil {
		t.Fatal(err)
	}
	if m.Tenanted() {
		t.Fatal("fixture: the plain app declares tenancy")
	}
	p, err := ownership.New(bg, db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func count(t *testing.T, db *sql.DB) int {
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM requests`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An app without tenancy refuses both calls, for a valid tenant and an
// invalid one, and deletes nothing.
func TestAnAppWithoutTenancyRefusesUsageAndExpire(t *testing.T) {
	p, db := plain(t)
	for _, tenant := range []string{"ws-a", "", "%"} {
		if _, _, err := fixture.Usage(bg, p, tenant); err == nil {
			t.Errorf("Usage(%q) answered for an app without tenancy", tenant)
		}
		if _, total, err := fixture.Expire(bg, p, tenant); err == nil || total != 0 {
			t.Errorf("Expire(%q) on an app without tenancy: total %d err %v", tenant, total, err)
		}
	}
	if count(t, db) != 2 {
		t.Error("Expire deleted rows of an app without tenancy")
	}
}

// The handler for an app without tenancy either cannot be built or refuses
// every request, even a perfect one.
func TestTheHandlerOfAnAppWithoutTenancyRefusesEverything(t *testing.T) {
	p, db := plain(t)
	t.Setenv(fixture.TokenEnv, strings.Repeat("k", 40))
	h, ok := fixture.NewHandler(p, quiet())
	if !ok {
		return
	}
	for _, path := range []string{"/_kit/tenant/usage", "/_kit/tenant/expire"} {
		r := httptest.NewRequest("POST", path, strings.NewReader("tenant=ws-a"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Authorization", "Bearer "+strings.Repeat("k", 40))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == http.StatusOK {
			t.Errorf("%s answered 200 for an app without tenancy", path)
		}
	}
	if count(t, db) != 2 {
		t.Error("rows went")
	}
}

// An app that sets no Internal handler starts no second listener, even if
// the server sets KIT_INTERNAL_ADDR and KIT_TENANT_TOKEN.
func TestNoInternalHandlerMeansNoListenerWhateverTheEnvironment(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	t.Setenv(fixture.InternalAddrEnv, addr)
	t.Setenv(fixture.TokenEnv, strings.Repeat("k", 40))

	mainLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: "https://plaindemo.example.org", App: "plaindemo", Log: quiet()})
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() {
		done <- serve.RunWith(ctx, serve.Options{Listener: mainLn, Handler: rt, DrainDelay: -1, Log: quiet()})
	}()
	time.Sleep(300 * time.Millisecond)
	c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err == nil {
		c.Close()
		t.Error("a listener is up on KIT_INTERNAL_ADDR for an app with no Internal handler")
	}
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("RunWith: %v", err)
	}
}

// The router refuses at start-up any pattern under /_kit/, with or without
// a method, for every access level.
func TestTheRouterRefusesKitPaths(t *testing.T) {
	patterns := []string{
		"/_kit/", "/_kit/tenant/expire", "/_kit/tenant/usage", "POST /_kit/tenant/expire",
		"GET /_kit/{rest...}", "/_kit/{$}", "/_kit/x/",
	}
	for _, p := range patterns {
		rt := router.New(router.Options{PublicOrigin: "https://plaindemo.example.org", App: "plaindemo", Log: quiet()})
		if !panics(func() {
			rt.HandleFunc(p, access.Public("reviewer test"), func(http.ResponseWriter, *http.Request) {})
		}) {
			t.Errorf("the router accepted %q", p)
		}
		if !panics(func() {
			rt.HandleFunc(p, access.Role("user"), func(http.ResponseWriter, *http.Request) {})
		}) {
			t.Errorf("the router accepted %q at role user", p)
		}
	}
}

// Stricter: "/_kit" itself is refused too, since it is the same reserved
// name and a later ServeMux redirect could join the two. (Finding.)
func TestTheRouterRefusesTheBareKitPath(t *testing.T) {
	rt := router.New(router.Options{PublicOrigin: "https://plaindemo.example.org", App: "plaindemo", Log: quiet()})
	if !panics(func() {
		rt.HandleFunc("/_kit", access.Public("reviewer test"), func(http.ResponseWriter, *http.Request) {})
	}) {
		t.Error("the router accepted /_kit")
	}
}

// The reservation is exact: neighbouring paths an app may well use are
// still accepted, so existing apps keep starting.
func TestTheRouterStillAcceptsNeighbouringPaths(t *testing.T) {
	for _, p := range []string{"/kit/", "/_kitchen/", "/x/_kit/", "/_kits", "GET /k_it/", "/_KIT_NOTES/"} {
		rt := router.New(router.Options{PublicOrigin: "https://plaindemo.example.org", App: "plaindemo", Log: quiet()})
		if panics(func() {
			rt.HandleFunc(p, access.Public("reviewer test"), func(http.ResponseWriter, *http.Request) {})
		}) {
			t.Errorf("the router refused %q, which is not under /_kit/", p)
		}
	}
}

// A wildcard route registered by the app cannot answer under /_kit/ at run
// time. (Finding: refusing the literal prefix at registration does not
// cover "/{a}/tenant/expire" or a catch-all "/"; the router should answer
// 404 for every /_kit/ request before its mux.)
func TestNoAppRouteAnswersUnderKitAtRunTime(t *testing.T) {
	for _, pattern := range []string{"/", "/{a}/tenant/expire", "/{a}/{b...}", "POST /{a}/tenant/{op}"} {
		rt := router.New(router.Options{PublicOrigin: "https://plaindemo.example.org", App: "plaindemo", Log: quiet(), MaxInFlight: -1})
		rt.HandleFunc(pattern, access.Public("reviewer catch-all"), func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "app answered")
		})
		for _, path := range []string{"/_kit/tenant/expire", "/_kit/tenant/usage", "/_kit/"} {
			r := httptest.NewRequest("POST", path, strings.NewReader("tenant=ws-a"))
			r.Header.Set("Origin", "https://plaindemo.example.org")
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			rt.ServeHTTP(w, r)
			if strings.Contains(w.Body.String(), "app answered") {
				t.Errorf("route %q answered %s", pattern, path)
			}
		}
	}
}

// Routes() and the Caddy snippet never list a /_kit/ path.
func TestRoutesNeverListKitPaths(t *testing.T) {
	rt := router.New(router.Options{PublicOrigin: "https://plaindemo.example.org", App: "plaindemo", Log: quiet()})
	for _, r := range rt.Routes() {
		if strings.HasPrefix(r.Path, "/_kit") {
			t.Errorf("Routes lists %s", r.Path)
		}
	}
	if strings.Contains(rt.Table(), "/_kit") {
		t.Error("the route table names /_kit")
	}
}

// The job queue's ExpireTenant refuses an invalid tenant, the empty string
// above all, and leaves untenanted jobs in an app without tenancy.
func TestExpireTenantOnAPlainQueueKeepsUntenantedJobs(t *testing.T) {
	_, db := plain(t)
	q, err := jobs.New(bg, db, jobs.Options{Poll: 5 * time.Millisecond, Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, _, err := q.Enqueue(bg, "work", nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"", "%", "NULL", "null"} {
		_ = fixture.ExpireJobs(bg, q, bad)
	}
	if err := fixture.ExpireJobs(bg, q, ""); err == nil {
		t.Error("ExpireTenant accepted the empty tenant")
	}
	var n int
	db.QueryRow(`SELECT count(*) FROM kit_jobs`).Scan(&n)
	if n != 3 {
		t.Errorf("untenanted jobs: %d, want 3", n)
	}
}

func panics(f func()) (did bool) {
	defer func() {
		if recover() != nil {
			did = true
		}
	}()
	f()
	return false
}
