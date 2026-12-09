package router

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/internal/verified"
)

// A write must name the team the gateway signed, in the form field or the
// header, when Options.BindTeam is set. The record that the app declares
// teams is process-wide, so this runs in a child process, as the test of the
// team claim does.
func TestBindTeamRefusesAWriteThatDoesNotNameItsTeam(t *testing.T) {
	k := signedid.Generate()
	send := func(bind bool, team string, build func() *http.Request) (code int, body string) {
		v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", Keys: gateway.KeySet{k.KID: k.Public()}})
		if err != nil {
			t.Fatal(err)
		}
		rt := New(Options{PublicOrigin: origin, App: "notes", Assertion: v, BindTeam: bind})
		var got string
		rt.HandleFunc("POST /save", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
			// The handler still reads its form after the router looked at it.
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			got = r.PostFormValue("body")
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
				_ = r.ParseMultipartForm(1 << 20)
				got = r.FormValue("body")
			}
		})
		rt.HandleFunc("GET /view", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {})
		r := build()
		r.Header.Set("Origin", origin)
		r.Header.Set(gateway.HeaderEmail, "u@example.net")
		r.Header.Set(gateway.HeaderUser, "u@example.net")
		r.Header.Set(gateway.HeaderRoles, "user")
		c := signedid.NewClaims("notes", "u@example.net", "user", "person", time.Now())
		c.Team = team
		r.Header.Set(gateway.HeaderAssertion, k.Mint(c))
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, r)
		return w.Code, got + "|" + w.Body.String()
	}
	form := func(fields ...string) func() *http.Request {
		return func() *http.Request {
			v := strings.Join(fields, "&")
			r := httptest.NewRequest("POST", "/save", strings.NewReader(v))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}
	}
	multi := func(fields ...string) func() *http.Request {
		return func() *http.Request {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			for i := 0; i+1 < len(fields); i += 2 {
				_ = mw.WriteField(fields[i], fields[i+1])
			}
			mw.Close()
			r := httptest.NewRequest("POST", "/save", &b)
			r.Header.Set("Content-Type", mw.FormDataContentType())
			return r
		}
	}
	jsonWith := func(hdr ...string) func() *http.Request {
		return func() *http.Request {
			r := httptest.NewRequest("POST", "/save", strings.NewReader(`{"body":"x"}`))
			r.Header.Set("Content-Type", "application/json")
			for _, h := range hdr {
				r.Header.Add(BindHeader, h)
			}
			return r
		}
	}
	if os.Getenv("ROUTER_BIND_CHILD") == "1" {
		gateway.RequireTeams()
		for name, c := range map[string]struct {
			bind  bool
			team  string
			build func() *http.Request
			want  int
		}{
			"field names the team":           {true, "ws-a", form("body=hi", "kit_team=ws-a"), 200},
			"field names another team":       {true, "ws-a", form("body=hi", "kit_team=ws-b"), 409},
			"field missing":                  {true, "ws-a", form("body=hi"), 409},
			"field empty":                    {true, "ws-a", form("body=hi", "kit_team="), 409},
			"field twice":                    {true, "ws-a", form("body=hi", "kit_team=ws-a", "kit_team=ws-a"), 409},
			"multipart field names the team": {true, "ws-a", multi("body", "hi", "kit_team", "ws-a"), 200},
			"multipart field missing":        {true, "ws-a", multi("body", "hi"), 409},
			"multipart another team":         {true, "ws-a", multi("body", "hi", "kit_team", "ws-b"), 409},
			"header names the team":          {true, "ws-a", jsonWith("ws-a"), 200},
			"header names another team":      {true, "ws-a", jsonWith("ws-b"), 409},
			"header twice":                   {true, "ws-a", jsonWith("ws-a", "ws-a"), 409},
			"json with no header":            {true, "ws-a", jsonWith(), 409},
			"a query string field is not it": {true, "ws-a", func() *http.Request {
				r := form("body=hi")()
				r.URL.RawQuery = "kit_team=ws-a"
				return r
			}, 409},
			"a read is not bound":      {true, "ws-a", func() *http.Request { return httptest.NewRequest("GET", "/view", nil) }, 200},
			"no team, nothing to bind": {true, "", form("body=hi"), 200},
			"not set: no refusal":      {false, "ws-a", form("body=hi"), 200},
		} {
			if code, body := send(c.bind, c.team, c.build); code != c.want {
				t.Errorf("%s: %d (%q), want %d", name, code, body, c.want)
			} else if c.want == 409 && !strings.Contains(body, "Reload the page") {
				t.Errorf("%s: the refusal does not ask for a reload: %q", name, body)
			} else if c.want == 200 && c.bind && strings.Contains(name, "field names") && !strings.HasPrefix(body, "hi|") {
				t.Errorf("%s: the handler read %q, want its form intact", name, body)
			}
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBindTeamRefusesAWriteThatDoesNotNameItsTeam$", "-test.count=1")
	cmd.Env = append(os.Environ(), "ROUTER_BIND_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("with teams required:\n%s", out)
	}
}

func TestTeamFieldAndHeaders(t *testing.T) {
	ctx := verified.Mark(context.Background(), "ws-a")
	if got := string(TeamField(ctx)); got != `<input type="hidden" name="kit_team" value="ws-a">` {
		t.Errorf("TeamField %q", got)
	}
	if got := TeamHeaders(ctx); got != `{"X-Kit-Team":"ws-a"}` {
		t.Errorf("TeamHeaders %q", got)
	}
	none := verified.Mark(context.Background(), "")
	for _, c := range []context.Context{none, context.Background()} {
		if TeamField(c) != "" || TeamHeaders(c) != "{}" {
			t.Errorf("a request with no team got %q and %q", TeamField(c), TeamHeaders(c))
		}
	}
}
