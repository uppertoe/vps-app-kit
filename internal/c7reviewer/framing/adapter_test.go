// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
// (copy every file in this folder into internal/c7reviewer/framing/).
//
// adapter_test.go is the only file that names C7's open signatures. Every
// other file goes through the helpers here, so when C7's real API differs
// from the design note, only this file changes. Each OPEN comment marks a
// signature the design does not pin down.
package framing

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/frame"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/serve"
)

const (
	appName   = "bookings"
	publicURL = "https://bookings.backbar.run"
	desk      = "https://frontdesk.backbar.run"
	issuer    = "https://signin.backbar.run"

	envFrameAncestor = "FRAME_ANCESTOR"
	envBuiltURL      = "BUILT_URL"
	headerAssertion  = "X-Gateway-Assertion"
	scriptPath       = "/kit-frame.js" // no longer a route (revision)
)

// current is the frame.Config the last successful startup built.
var current frame.Config

// frameTag is Config.Tag(ctx) on the running app's Config.
func frameTag(ctx context.Context) string { return string(current.Tag(ctx)) }

// builtURL is Config.BuiltURL() on the running app's Config.
func builtURL() string { return current.BuiltURL() }

// newConfig is frame.New, which applies the same checks as FromEnv.
func newConfig(ancestor, publicOrigin, app, built string) (frame.Config, error) {
	return frame.New(ancestor, publicOrigin, app, built)
}

// healthcheck is serve.HealthcheckTo(addr, stdout, stderr), the testable
// form of the -healthcheck mode.
func healthcheck(addr string, stdout, stderr io.Writer) int {
	return serve.HealthcheckTo(addr, stdout, stderr)
}

// setting is an environment variable that is either unset or set to v.
type setting struct {
	set bool
	v   string
}

func unset() setting          { return setting{} }
func val(v string) setting    { return setting{set: true, v: v} }
func (s setting) on() bool    { return s.set }
func (s setting) str() string { return s.v }

type cfg struct {
	FrameAncestor setting
	BuiltURL      setting
	// PublicOrigin is router.Options.PublicOrigin. Default publicURL.
	PublicOrigin string
	// NoApp leaves router.Options.App empty.
	NoApp bool
	Mode  gateway.AssertionMode
	// CatchAll registers a public "GET /" page as well.
	CatchAll bool
	// ExtraRoutes run after the fixture routes are registered.
	ExtraRoutes func(rt *router.Router)
	// Ready is serve.Options.Ready.
	Ready func(context.Context) error
	// Wrap, if set, wraps the router before serve sees it, as an app that
	// adds its own middleware does.
	Wrap func(http.Handler) http.Handler
}

func (c cfg) origin() string {
	if c.PublicOrigin == "" {
		return publicURL
	}
	return c.PublicOrigin
}

func setEnv(t *testing.T, k string, s setting) {
	t.Helper()
	t.Setenv(k, s.v) // registers the restore
	if !s.set {
		os.Unsetenv(k)
	}
}

func applyEnv(t *testing.T, c cfg) {
	t.Helper()
	setEnv(t, envFrameAncestor, c.FrameAncestor)
	setEnv(t, envBuiltURL, c.BuiltURL)
	// The assertion mode is passed explicitly; keep the environment quiet.
	setEnv(t, gateway.EnvAssertion, unset())
}

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// verifier builds a verifier in mode m that reads a real key set file, so
// that the file's path, the issuer and the key ID exist to be leaked.
func verifier(t *testing.T, m gateway.AssertionMode) (*gateway.Verifier, string, string) {
	t.Helper()
	k := signedid.Generate()
	path := filepath.Join(t.TempDir(), "signing-keys.pub")
	if err := os.WriteFile(path, []byte(k.Line()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: m, App: appName, KeysFile: path, Issuer: issuer, Log: discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.Close)
	return v, path, k.KID
}

type fakeWebhook struct{}

func (fakeWebhook) VerifiesSignatures() {}
func (fakeWebhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func page(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, "<head>%s</head>\npath=%s\n", frameTag(r.Context()), r.URL.Path)
}

func registerFixture(rt *router.Router, catchAll bool) {
	pub := access.Public("a page anyone may read")
	rt.HandleFunc("GET /{$}", pub, page)
	rt.HandleFunc("GET /boats", pub, page)
	rt.HandleFunc("GET /files/{rest...}", pub, page)
	rt.HandleFunc("POST /bookings", pub, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	rt.HandleFunc("GET /members", access.UserOrNetwork(), page)
	rt.Handle("POST /hooks/github", access.Webhook("GitHub deliveries"), fakeWebhook{})
	if catchAll {
		rt.HandleFunc("GET /", pub, page)
	}
}

// startup builds the Config with frame.FromEnv, as the design says an app
// does, and the router with it. An error from FromEnv, or a panic from
// router.New, is the app refusing to start.
func startup(t *testing.T, c cfg) (rt *router.Router, v *gateway.Verifier, err error) {
	t.Helper()
	applyEnv(t, c)
	v, _, _ = verifier(t, c.Mode)
	app := appName
	if c.NoApp {
		app = ""
	}
	fc, err := frame.FromEnv(c.origin(), app)
	if err != nil {
		return nil, v, err
	}
	defer func() {
		if p := recover(); p != nil {
			rt, err = nil, fmt.Errorf("start-up refused: %v", p)
		}
	}()
	rt = router.New(router.Options{PublicOrigin: c.origin(), App: app, AppName: "Bookings",
		Assertion: v, Log: discard, MaxInFlight: -1, Frame: fc})
	registerFixture(rt, c.CatchAll)
	if c.ExtraRoutes != nil {
		c.ExtraRoutes(rt)
	}
	current = fc
	return rt, v, nil
}

// app is a running server built from cfg.
type app struct {
	base   string
	addr   string
	router *router.Router
	client *http.Client
}

func mustStart(t *testing.T, c cfg) *app {
	t.Helper()
	rt, _, err := startup(t, c)
	if err != nil {
		t.Fatalf("the app did not start: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var h http.Handler = rt
	if c.Wrap != nil {
		h = c.Wrap(rt)
	}
	o := serve.Options{Listener: ln, Handler: h, Log: discard, Ready: c.Ready, DrainDelay: -1, ShutdownTimeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = serve.RunWith(ctx, o); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &app{
		base: "http://" + ln.Addr().String(), addr: ln.Addr().String(), router: rt,
		client: &http.Client{Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// Request headers a browser sends.
var (
	topLevel = http.Header{"Sec-Fetch-Dest": {"document"}, "Sec-Fetch-Mode": {"navigate"},
		"Sec-Fetch-Site": {"none"}, "Sec-Fetch-User": {"?1"}}
	framed = http.Header{"Sec-Fetch-Dest": {"iframe"}, "Sec-Fetch-Mode": {"navigate"},
		"Sec-Fetch-Site": {"same-site"}}
	noFetch = http.Header{}
)

func merge(hs ...http.Header) http.Header {
	out := http.Header{}
	for _, h := range hs {
		for k, v := range h {
			out[k] = append([]string(nil), v...)
		}
	}
	return out
}

type resp struct {
	status int
	header http.Header
	body   string
}

func (a *app) do(t *testing.T, method, path string, h http.Header) resp {
	t.Helper()
	req, err := http.NewRequest(method, a.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	res, err := a.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{res.StatusCode, res.Header, string(b)}
}

func (a *app) get(t *testing.T, path string, h http.Header) resp {
	return a.do(t, http.MethodGet, path, h)
}

// raw sends a request line exactly as given, for targets that Go's client
// would normalise (backslashes, encoded slashes, dot segments).
func (a *app) raw(t *testing.T, method, target string, h http.Header) resp {
	t.Helper()
	conn, err := net.DialTimeout("tcp", a.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: bookings.backbar.run\r\nConnection: close\r\n", method, target)
	for k, vs := range h {
		for _, v := range vs {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(conn, b.String()); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("%s %q: %v", method, target, err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return resp{res.StatusCode, res.Header, string(body)}
}
