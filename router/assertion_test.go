package router

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

func signedRouter(t *testing.T, mode gateway.AssertionMode, k signedid.Key, log *slog.Logger) *Router {
	t.Helper()
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: mode, App: "notes", Keys: gateway.KeySet{k.KID: k.Public()}, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	rt := New(Options{PublicOrigin: origin, App: "notes", Assertion: v})
	rt.HandleFunc("GET /notes", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		id, _ := gateway.From(r.Context())
		w.Write([]byte("reader:" + id.Reader))
	})
	rt.HandleFunc("GET /{$}", access.Public("home"), func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("assertion:" + r.Header.Get(gateway.HeaderAssertion) + " reader:" + r.Header.Get(gateway.HeaderReader)))
	})
	return rt
}

func signedRequest(path, sub, roles, tok string) *http.Request {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set(gateway.HeaderUser, sub)
	r.Header.Set(gateway.HeaderEmail, sub)
	r.Header.Set(gateway.HeaderRoles, roles)
	if tok != "" {
		r.Header.Set(gateway.HeaderAssertion, tok)
	}
	return r
}

func TestAssertionModes(t *testing.T) {
	k, stranger := signedid.Generate(), signedid.Generate()
	good := k.Mint(signedid.NewClaims("notes", "ann@example.org", "user", "person", time.Now()))
	forged := stranger.Mint(signedid.NewClaims("notes", "ann@example.org", "user", "person", time.Now()))
	elsewhere := k.Mint(signedid.NewClaims("payroll", "ann@example.org", "user", "person", time.Now()))
	cases := []struct {
		name                  string
		tok                   string
		sub, roles            string
		off, warn, enforce    int
		wantReader, wantWarns string
	}{
		{"the gateway's assertion", good, "ann@example.org", "user", 200, 200, 200, "person", ""},
		{"no assertion", "", "ann@example.org", "user", 200, 200, 401, "", "no signed identity assertion"},
		{"another gateway's key", forged, "ann@example.org", "user", 200, 200, 401, "", "names a key"},
		{"issued for another app", elsewhere, "ann@example.org", "user", 200, 200, 401, "", "another app"},
		{"headers changed", good, "boss@example.org", "user", 200, 200, 401, "", "identity headers differ"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, m := range []struct {
				mode gateway.AssertionMode
				want int
			}{{gateway.AssertionOff, c.off}, {gateway.AssertionWarn, c.warn}, {gateway.AssertionEnforce, c.enforce}} {
				var logs bytes.Buffer
				rt := signedRouter(t, m.mode, k, slog.New(slog.NewTextHandler(&logs, nil)))
				w := httptest.NewRecorder()
				rt.ServeHTTP(w, signedRequest("/notes", c.sub, c.roles, c.tok))
				if w.Code != m.want {
					t.Errorf("%s: %d, want %d", m.mode, w.Code, m.want)
				}
				if m.mode != gateway.AssertionOff && w.Code == 200 && w.Body.String() != "reader:"+c.wantReader {
					t.Errorf("%s: %q, want reader %q", m.mode, w.Body.String(), c.wantReader)
				}
				if m.mode == gateway.AssertionWarn && c.wantWarns != "" && !strings.Contains(logs.String(), c.wantWarns) {
					t.Errorf("warn mode logged nothing about %q:\n%s", c.wantWarns, logs.String())
				}
				if m.mode == gateway.AssertionWarn && c.wantWarns == "" && logs.Len() != 0 {
					t.Errorf("warn mode logged a good assertion:\n%s", logs.String())
				}
			}
		})
	}
}

// A public route never sees the assertion or a reader header.
func TestPublicRoutesNeverSeeTheAssertion(t *testing.T) {
	k := signedid.Generate()
	rt := signedRouter(t, gateway.AssertionEnforce, k, nil)
	r := signedRequest("/", "ann@example.org", "user", k.Mint(signedid.NewClaims("notes", "ann@example.org", "user", "person", time.Now())))
	r.Header.Set(gateway.HeaderReader, "person")
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, r)
	if w.Body.String() != "assertion: reader:" {
		t.Fatalf("%q", w.Body.String())
	}
}

func TestAssertionFromEnvironment(t *testing.T) {
	k := signedid.Generate()
	path := filepath.Join(t.TempDir(), "signing-keys.pub")
	if err := os.WriteFile(path, []byte(k.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gateway.ForgetKeysFile(path) })
	t.Setenv(gateway.EnvAssertion, "enforce")
	t.Setenv(gateway.EnvSigningKeysFile, path)
	rt := New(Options{PublicOrigin: origin, App: "notes"})
	rt.HandleFunc("GET /notes", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {})
	for tok, want := range map[string]int{
		"": 401,
		k.Mint(signedid.NewClaims("notes", "ann@example.org", "user", "person", time.Now())): 200,
	} {
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, signedRequest("/notes", "ann@example.org", "user", tok))
		if w.Code != want {
			t.Errorf("assertion %q: %d, want %d", tok, w.Code, want)
		}
	}
	for name, setup := range map[string]func(){
		"no app name":       func() {},
		"a misspelt mode":   func() { t.Setenv(gateway.EnvAssertion, "enforced") },
		"a missing key set": func() { t.Setenv(gateway.EnvSigningKeysFile, filepath.Join(t.TempDir(), "none")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(gateway.EnvAssertion, "enforce")
			t.Setenv(gateway.EnvSigningKeysFile, path)
			setup()
			app := "notes"
			if name == "no app name" {
				app = ""
			}
			defer func() {
				if recover() == nil {
					t.Fatal("New did not panic")
				}
			}()
			New(Options{PublicOrigin: origin, App: app})
		})
	}
}
