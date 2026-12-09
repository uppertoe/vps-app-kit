// target: internal/c1reviewer/plain (package plain_test)
//
// An app with no tenancy declared ignores every tenant claim and header:
// it never reads the claim, never refuses a request because of it, and
// its conditions do not change even if an identity somehow carries a
// tenant. Its background jobs see the same context they did on main.
package plain_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

const plainApp = "tenantdemo"

func plainRouter(t *testing.T, k signedid.Key) *router.Router {
	t.Helper()
	plainPolicy(t) // the plain manifest is loaded, as at start-up
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: plainApp, Keys: gateway.KeySet{k.KID: k.Public()},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: "https://tenantdemo.example.org", App: plainApp, Assertion: v})
	rt.HandleFunc("GET /mine", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		id, _ := gateway.From(r.Context())
		_ = json.NewEncoder(w).Encode(map[string]any{"tenant": id.Tenant, "email": id.Email})
	})
	return rt
}

func plainSigned(k signedid.Key, rawTenant string) *http.Request {
	c := signedid.NewClaims(plainApp, "ann@example.org", "user", "person", time.Now())
	b, _ := json.Marshal(c)
	if rawTenant != "" {
		b = append(b[:len(b)-1], []byte(`,"tenant":`+rawTenant+`}`)...)
	}
	r := httptest.NewRequest("GET", "/mine", nil)
	r.Header.Set(gateway.HeaderUser, "ann@example.org")
	r.Header.Set(gateway.HeaderEmail, "ann@example.org")
	r.Header.Set(gateway.HeaderRoles, "user")
	r.Header.Set(gateway.HeaderAssertion, k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, b))
	return r
}

func TestPlainAppIgnoresTenantClaimsAndHeaders(t *testing.T) {
	k := signedid.Generate()
	rt := plainRouter(t, k)
	for _, c := range []struct {
		name   string
		claim  string
		header []string
	}{
		{"no claim, no header", "", nil},
		{"valid claim", `"alpha"`, nil},
		{"malformed claim (number)", `5`, nil},
		{"malformed claim (upper case)", `"ALPHA"`, nil},
		{"malformed claim (null)", `null`, nil},
		{"claim with a differing header", `"alpha"`, []string{"beta"}},
		{"header only", "", []string{"beta"}},
		{"repeated header", "", []string{"alpha", "beta"}},
	} {
		r := plainSigned(k, c.claim)
		for _, h := range c.header {
			r.Header.Add(gateway.HeaderTenant, h)
		}
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("%s: %d; a plain app must not refuse a request over a tenant", c.name, w.Code)
			continue
		}
		if !strings.Contains(w.Body.String(), `"tenant":""`) {
			t.Errorf("%s: the plain app read a tenant: %s", c.name, w.Body.String())
		}
	}
}

// Even an identity that carries a tenant (from a bug, a job or a test) gives
// a plain app exactly main's conditions.
func TestPlainConditionsIgnoreAnIdentitysTenant(t *testing.T) {
	p := plainPolicy(t)
	want := conditions(t, p, ctxFor)
	got := conditions(t, p, func(id *gateway.Identity) context.Context {
		if id == nil {
			return context.Background()
		}
		with := *id
		with.Tenant = "alpha"
		return verified.MarkPerson(gateway.WithIdentity(context.Background(), with), with.Email, with.Roles)
	})
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		for i := range want {
			if i >= len(got) || got[i] != want[i] {
				t.Fatalf("a tenant on the identity changed a plain condition:\n with    %s\n without %s", at(got, i), want[i])
			}
		}
		t.Fatal("a tenant on the identity changed the plain conditions")
	}
}

func at(xs []string, i int) string {
	if i < len(xs) {
		return xs[i]
	}
	return "<none>"
}

// On main the runner attaches no identity to a job's context. A plain app's
// jobs must see the same: gateway.From answers false, whether or not the
// enqueuing request carried an identity.
func TestPlainJobsSeeNoIdentity(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	q, err := jobs.New(context.Background(), db, jobs.Options{Poll: 5 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := map[string]bool{}
	q.Handle("work", func(ctx context.Context, j jobs.Job) error {
		_, ok := gateway.From(ctx)
		mu.Lock()
		got[string(j.Payload)] = ok
		mu.Unlock()
		return nil
	})
	for p, ctx := range map[string]context.Context{
		"none":   context.Background(),
		"person": verified.MarkPerson(gateway.WithIdentity(context.Background(), gateway.Identity{Email: "ann@example.org", Roles: []string{"user"}}), "ann@example.org", []string{"user"}),
	} {
		if _, _, err := q.Enqueue(ctx, "work", []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = q.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the jobs did not run")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for p, ok := range got {
		if ok {
			t.Errorf("job %q: the runner attached an identity in a plain app", p)
		}
	}
}
