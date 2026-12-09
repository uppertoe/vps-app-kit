package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/internal/teamfiles"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

func TestBindHTML(t *testing.T) {
	const page = `<!doctype html><html><head><title>t</title></head><body class="x"><form method="post" action="/a"><input name="b"></form>` +
		`<FORM action="/b" METHOD="POST"></FORM><form method="get" action="/s"></form><form action="/c"></form></body></html>`
	got := string(bindHTML([]byte(page), "ws-a"))
	field := `<input type="hidden" name="kit_team" value="ws-a">`
	if n := strings.Count(got, field); n != 3 {
		t.Errorf("%d fields, want 3 (post, POST and the default method):\n%s", n, got)
	}
	if !strings.Contains(got, `<form method="get" action="/s"></form>`) {
		t.Errorf("a GET form was changed:\n%s", got)
	}
	if !strings.Contains(got, `<body hx-headers='{"X-Kit-Team":"ws-a"}' class="x">`) {
		t.Errorf("the body has no hx-headers:\n%s", got)
	}
	if !strings.Contains(got, `<meta name="kit-team" content="ws-a"></head>`) {
		t.Errorf("the head has no meta tag:\n%s", got)
	}
	// An author who used TeamField, or set hx-headers, is not doubled.
	own := `<html><head></head><body hx-headers='{"a":"b"}'><form method="post">` + field + `</form></body></html>`
	if got := string(bindHTML([]byte(own), "ws-a")); strings.Count(got, "kit_team") != 1 || strings.Contains(got, "X-Kit-Team") {
		t.Errorf("the page's own binding was added to:\n%s", got)
	}
	// A fragment with no head or body still has its form bound.
	if got := string(bindHTML([]byte(`<form method="post"></form>`), "ws-a")); !strings.Contains(got, field) {
		t.Errorf("a fragment: %s", got)
	}
}

// With the team files on, the router makes a verified team's file, binds the
// pages it sends and refuses an unbound write. The records of teams are
// process-wide, so this runs in a child process.
func TestTeamFilesOnTheRouter(t *testing.T) {
	if os.Getenv("ROUTER_FILES_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTeamFilesOnTheRouter$", "-test.count=1")
		cmd.Env = append(os.Environ(), "ROUTER_FILES_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("in the child:\n%s", out)
		}
		return
	}
	gateway.RequireTeams()
	dir := t.TempDir()
	st, err := teamstore.New(teamstore.Options{DataDir: dir, Migrations: fstest.MapFS{
		"0001_t.sql": {Data: []byte(`CREATE TABLE t (id TEXT PRIMARY KEY)`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	teamfiles.Set(st)
	defer teamfiles.Clear()
	// A file in ws-bad's folder that names another team cannot be opened.
	otherDir := t.TempDir()
	other, err := teamstore.New(teamstore.Options{DataDir: otherDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Ensure(verified.Mark(context.Background(), "ws-other")); err != nil {
		t.Fatal(err)
	}
	other.Close()
	b, _ := os.ReadFile(filepath.Join(otherDir, "teams", "ws-other", "team.db"))
	_ = os.MkdirAll(filepath.Join(dir, "teams", "ws-bad"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "teams", "ws-bad", "team.db"), b, 0o600)

	k := signedid.Generate()
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", Keys: gateway.KeySet{k.KID: k.Public()}})
	if err != nil {
		t.Fatal(err)
	}
	rt := New(Options{PublicOrigin: origin, App: "notes", Assertion: v})
	rt.HandleFunc("GET /page", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head></head><body><form method="post" action="/save"></form></body></html>`))
	})
	rt.HandleFunc("GET /data", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"form":"<form method=\"post\">"}`))
	})
	rt.HandleFunc("GET /sniffed", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><body><form method="post"></form></body></html>`))
	})
	rt.HandleFunc("POST /save", access.Role("user"), func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("saved")) })
	do := func(method, path, team string, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if method == "POST" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		r.Header.Set("Origin", origin)
		r.Header.Set(gateway.HeaderEmail, "u@example.net")
		r.Header.Set(gateway.HeaderUser, "u@example.net")
		r.Header.Set(gateway.HeaderRoles, "user")
		c := signedid.NewClaims("notes", "u@example.net", "user", "person", time.Now())
		c.Team = team
		r.Header.Set(gateway.HeaderAssertion, k.Mint(c))
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, r)
		return w
	}
	teams := func() string { // the team made by requests, not the planted ws-bad
		l, _ := st.Teams()
		var out []string
		for _, n := range l {
			if n != "ws-bad" {
				out = append(out, n)
			}
		}
		return strings.Join(out, ",")
	}

	// The first request of a team makes its file, with Options.BindTeam unset.
	w := do("GET", "/page", "ws-a", "")
	if w.Code != 200 || teams() != "ws-a" {
		t.Fatalf("the first request: %d, teams %q", w.Code, teams())
	}
	body := w.Body.String()
	for _, want := range []string{`<input type="hidden" name="kit_team" value="ws-a">`, `hx-headers='{"X-Kit-Team":"ws-a"}'`, `<meta name="kit-team" content="ws-a">`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s:\n%s", want, body)
		}
	}
	if cl := w.Header().Get("Content-Length"); cl != "" && cl != strconv.Itoa(len(body)) {
		t.Errorf("Content-Length %s does not match the %d bytes sent", cl, len(body))
	}
	if body := do("GET", "/sniffed", "ws-a", "").Body.String(); !strings.Contains(body, "kit_team") {
		t.Errorf("a page with no Content-Type was not bound: %s", body)
	}
	// A page that is not HTML is sent as it was written.
	if body := do("GET", "/data", "ws-a", "").Body.String(); strings.Contains(body, "kit_team") {
		t.Errorf("JSON was changed: %s", body)
	}
	// A write is bound, and an unbound one is refused before any file is made.
	if got := do("POST", "/save", "ws-a", "kit_team=ws-a").Code; got != 200 {
		t.Errorf("a bound write: %d", got)
	}
	if got := do("POST", "/save", "ws-c", "x=1").Code; got != 409 || teams() != "ws-a" {
		t.Errorf("an unbound write: %d, teams %q; want 409 and no file for ws-c", got, teams())
	}
	if got := do("POST", "/save", "ws-a", "kit_team=ws-c").Code; got != 409 {
		t.Errorf("a write bound to another team: %d", got)
	}
	// A team whose file cannot be opened gets a plain 503, and ws-a is unaffected.
	if got := do("GET", "/page", "ws-bad", ""); got.Code != 503 || !strings.Contains(got.Body.String(), "cannot be opened") {
		t.Errorf("a bad team file: %d %q", got.Code, got.Body.String())
	}
	if got := do("GET", "/page", "ws-a", "").Code; got != 200 {
		t.Errorf("ws-a after ws-bad: %d", got)
	}
	// A removed team gets a plain 403, and no file is made for it.
	st.SetDead(verified.LifecycleKey, []string{"ws-gone"})
	if got := do("GET", "/page", "ws-gone", ""); got.Code != 403 || !strings.Contains(got.Body.String(), "removed") {
		t.Errorf("a tombstoned team: %d %q", got.Code, got.Body.String())
	}
	if teams() != "ws-a" {
		t.Errorf("a tombstoned team made a file: %q", teams())
	}
	// A person with no team has no file made.
	if do("GET", "/page", "", ""); teams() != "ws-a" {
		t.Errorf("a request with no team made a file: %q", teams())
	}
}

func TestBindWriterUnwrapsAndEscapes(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &bindWriter{ResponseWriter: rec}
	if w.Unwrap() != http.ResponseWriter(rec) {
		t.Error("Unwrap does not return the underlying writer")
	}
	if got := string(bindHTML([]byte(`<form method="post"></form>`), `a"><b`)); strings.Contains(got, `"><b`) {
		t.Errorf("team not escaped: %s", got)
	}
}
