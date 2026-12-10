// Package router registers an app's routes, each with an access level, and
// enforces that level on every request. It also generates the app's Caddy
// snippet from the same list (see caddy.go), so the app's gate and Caddy's
// gate are built from one declaration and cannot disagree.
//
// On a gated route the router reads the identity headers, refuses the
// request if they are missing, repeated or malformed, and refuses it again
// unless the level admits the identity, whatever Caddy has already decided.
// With GATEWAY_ASSERTION set, it also checks the gateway's signed identity
// assertion: in warn mode it logs a failure, and in enforce mode it refuses
// the request with 401 (see gateway.Verifier).
// On a public or webhook route it deletes the identity headers before the
// handler runs, so a handler there can never act on a forged identity.
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/frame"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/teamfiles"
	"github.com/uppertoe/vps-app-kit/internal/teamsetting"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/secure"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// Options configure a Router.
type Options struct {
	// Frame, from frame.FromEnv, lets one origin frame the app and sends
	// top-level visits into it. The zero value is off.
	Frame frame.Config
	// PublicOrigin is the app's address as browsers see it, such as
	// "https://bookings.example.org". Writes from any other origin are
	// refused. Required.
	PublicOrigin string
	// BindTeam makes the router refuse every write on a gated route, in an app
	// that declares teams, unless the request names the team it was made for
	// and that is the team the gateway signed: in the form field kit_team
	// (TeamField) or in the header X-Kit-Team (TeamHeaders). A form opened
	// under one team, then posted after the person's team changed, or a
	// hand-written form or fetch that leaves the binding out, is answered 409.
	// An app whose teams keep their records in files has the binding on
	// whatever this says, and the router adds the field and the header to its
	// pages itself (ownership.NewWithStore records that the app is so).
	BindTeam bool
	// MaxBody caps every request body except a webhook's. Default 64 KiB.
	MaxBody int64
	// MaxWebhookBody caps a webhook body, in the app and in Caddy.
	// Default 256 KiB.
	MaxWebhookBody int64
	// Deny writes the refusal page. status is 401 (no usable identity),
	// 403 (identity not admitted, or a cross-site write). The default
	// writes plain text.
	Deny func(w http.ResponseWriter, r *http.Request, status int)

	// MaxInFlight caps the requests the app answers at once. A request
	// beyond it waits in a queue of MaxQueue for up to QueueWait, and is
	// otherwise answered 503 with Retry-After at once, so that a burst
	// slows nobody already being served and the app never runs out of
	// memory. 0 takes the default (DefaultMaxInFlight, 32); a negative
	// value switches shedding off. GET /healthz is never shed, so the
	// container's health check does not fail under load.
	MaxInFlight int
	// MaxQueue is how many requests may wait for a free slot. 0 takes the
	// default (DefaultMaxQueue, 64); a negative value means none wait.
	MaxQueue int
	// QueueWait is how long a queued request waits before it is answered
	// 503. 0 takes the default (DefaultQueueWait, 500 ms).
	QueueWait time.Duration
	// RetryAfter is the delay a 503 asks the client to wait, rounded up to
	// whole seconds. 0 takes the default (DefaultRetryAfter, 2 s).
	RetryAfter time.Duration
	// AppName is the app's display name, the title in app.yaml, which the
	// busy answer names: "<AppName> has more requests than it can answer
	// at the moment." Empty reads "This app".
	AppName string
	// App is the app's name as the gateway knows it: app.yaml's name, which
	// the generated snippet passes to every import role guard and the
	// gateway signs as the assertion's audience. It is required when
	// GATEWAY_ASSERTION is warn or enforce.
	App string
	// Assertion checks the gateway's signed identity assertion on every
	// gated request. Nil builds one from the environment with
	// gateway.VerifierFromEnv(App): GATEWAY_ASSERTION (off, warn or
	// enforce; default off) and GATEWAY_SIGNING_KEYS_FILE (default
	// /etc/vps-auth/signing-keys.pub).
	Assertion *gateway.Verifier
	// Log receives the start-up line that names the assertion's mode, and
	// the verifier's reports when Assertion is nil. Default slog.Default().
	Log *slog.Logger

	// Busy writes the busy page, as Deny writes the refusal page, with the
	// sentence from BusyMessage. The router has already set Retry-After
	// and Cache-Control: no-store, and the status is always 503 whatever
	// Busy writes. Keep it cheap: it runs for every request turned away,
	// outside the limit, so it must not touch the database. The default
	// writes the sentence as plain text.
	Busy func(w http.ResponseWriter, r *http.Request, message string)
}

// Route is one registered route.
type Route struct {
	Pattern string // as given, such as "GET /admin/{id}"
	Method  string // "" when the pattern names none
	Path    string // the path part of the pattern
	Level   access.Level
}

// Router is an http.Handler.
type Router struct {
	mux    *http.ServeMux
	opts   Options
	routes []Route
	levels map[string]access.Level // path -> level
	// sealed is set by the first request; registering a route after that
	// panics. Atomic, because requests are served concurrently.
	sealed atomic.Bool
	// teamless makes the refusal for a teamless app log once.
	teamless sync.Once
	// shed bounds the requests answered at once; nil when switched off.
	shed *shedder
	// assert checks the signed identity assertion; its mode may be off.
	assert *gateway.Verifier
}

// New returns a Router with /healthz already registered as public.
func New(opts Options) *Router {
	if !secure.ExactOrigin(opts.PublicOrigin) {
		panic("router: Options.PublicOrigin must be an origin alone, such as https://app.example.org, with no path, query or credentials")
	}
	if opts.MaxBody == 0 {
		opts.MaxBody = 64 << 10
	}
	if opts.MaxWebhookBody == 0 {
		opts.MaxWebhookBody = 256 << 10
	}
	if opts.Deny == nil {
		opts.Deny = func(w http.ResponseWriter, r *http.Request, status int) {
			http.Error(w, http.StatusText(status), status)
		}
	}
	if opts.Assertion == nil {
		v, err := gateway.VerifierFromEnv(opts.App, opts.Log)
		if err != nil {
			panic("router: " + err.Error())
		}
		opts.Assertion = v
	} else if opts.Assertion.Mode() != gateway.AssertionOff && opts.App != "" && opts.Assertion.App() != opts.App {
		panic("router: Options.Assertion checks the audience " + opts.Assertion.App() + ", but Options.App is " + opts.App)
	}
	if m := opts.Assertion.Mode(); m != gateway.AssertionOff {
		log := opts.Log
		if log == nil {
			log = slog.Default()
		}
		log.Info("signed identity: "+m.String(), "app", opts.Assertion.App(), "keys", len(opts.Assertion.KeyIDs()), "file", opts.Assertion.KeysFile())
	}
	rt := &Router{mux: http.NewServeMux(), opts: opts, levels: map[string]access.Level{}, shed: newShedder(opts), assert: opts.Assertion}
	gateway.NoteRouterMode(opts.Assertion.Mode())
	if os.Getenv(frame.EnvAncestor) != "" && !opts.Frame.On() {
		lg := opts.Log
		if lg == nil {
			lg = slog.Default()
		}
		lg.Warn("framing: FRAME_ANCESTOR is set, but the app passes no frame.Config in router.Options.Frame, so it refuses to be framed; build one with frame.FromEnv")
	}
	rt.HandleFunc("GET /healthz", access.Public("container health check"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if err := teamsetting.Check(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if !gateway.TeamsRequired() && gateway.SendsTeams() {
			// The server says the gateway signs team claims, and no manifest
			// declared teams: fail the health check, so that a deploy keeps
			// the previous release. ownership.New refuses at start-up for an
			// app that calls it; this is the backstop for one that does not.
			http.Error(w, "the server sends team claims and app.yaml declares no teams", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	if gateway.DevHandler != nil {
		// Dev builds only. Not a Route, so it never reaches the Caddy snippet.
		rt.mux.Handle("/dev/identity", secure.Headers(gateway.DevHandler))
	}
	return rt
}

// HandleFunc is Handle for a function.
func (rt *Router) HandleFunc(pattern string, level access.Level, h http.HandlerFunc) {
	rt.Handle(pattern, level, h)
}

// Handle registers h at pattern (Go's ServeMux syntax, without a host) with
// the given access level. A path has exactly one level whatever the method,
// because Caddy matches on the path alone. It panics on a misuse, so the
// mistake stops the app at start-up rather than at the first request.
func (rt *Router) Handle(pattern string, level access.Level, h http.Handler) {
	if rt.sealed.Load() {
		panic("router: Handle after ServeHTTP")
	}
	if !level.Valid() {
		panic("router: " + pattern + " has no access level")
	}
	if _, verified := h.(interface{ VerifiesSignatures() }); level.IsWebhook() && !verified {
		panic("router: " + pattern + " is a webhook route, so its handler must come from webhook.Handler, which verifies every delivery")
	}
	method, path := splitPattern(pattern)
	if KitPath(path) {
		panic("router: " + pattern + " is under /_kit, which the kit keeps for its internal listener")
	}
	if prev, ok := rt.levels[path]; ok && !prev.Equal(level) {
		panic(fmt.Sprintf("router: %s is %s, but %s was already registered as %s; a path has one access level", pattern, level, path, prev))
	}
	if strings.HasPrefix(path, "/dev/") {
		panic("router: /dev/ is reserved for the dev stand-in")
	}
	rt.levels[path] = level
	rt.routes = append(rt.routes, Route{Pattern: pattern, Method: method, Path: path, Level: level})
	rt.mux.Handle(pattern, rt.wrap(level, h))
}

func splitPattern(p string) (method, path string) {
	p = strings.TrimSpace(p)
	if i := strings.IndexAny(p, " \t"); i >= 0 {
		method, path = p[:i], strings.TrimSpace(p[i+1:])
	} else {
		path = p
	}
	if !strings.HasPrefix(path, "/") {
		panic("router: pattern " + p + " must not name a host and must start with /")
	}
	return method, path
}

func (rt *Router) refuse(status int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) { rt.opts.Deny(w, r, status) }
}

// wrap builds the chain for one route. Read it top to bottom: headers, body
// cap, then the level's own checks, then the handler.
func (rt *Router) wrap(level access.Level, h http.Handler) http.Handler {
	var inner http.Handler
	switch {
	case level.IsWebhook():
		// No same-origin check (an outside service is the sender) and no
		// identity; the handler must verify the signature (package webhook).
		inner = secure.LimitBody(rt.opts.MaxWebhookBody, stripIdentity(h))
	case level.Anonymous():
		inner = secure.LimitBody(rt.opts.MaxBody,
			secure.SameOrigin(rt.opts.PublicOrigin, rt.refuse(http.StatusForbidden))(stripIdentity(h)))
	default:
		inner = secure.NoStore(secure.LimitBody(rt.opts.MaxBody,
			secure.SameOrigin(rt.opts.PublicOrigin, rt.refuse(http.StatusForbidden))(rt.gate(level, h))))
	}
	return secure.HeadersFramedBy(rt.opts.Frame.Ancestor(), dropTeamHeader(inner))
}

// dropTeamHeader deletes Remote-Tenant and Remote-Team on every route. The gateway never
// sends it (the team travels only in the signed assertion), so any copy
// came from somewhere else, and nothing may read it.
func dropTeamHeader(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.DeleteHeader(r.Header, gateway.HeaderTenant)
		gateway.DeleteHeader(r.Header, gateway.HeaderTeam)
		h.ServeHTTP(w, r)
	})
}

func stripIdentity(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gateway.StripHeaders(r)
		h.ServeHTTP(w, r)
	})
}

func (rt *Router) gate(level access.Level, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := teamsetting.Check(); err != nil {
			rt.teamless.Do(func() {
				lg := rt.opts.Log
				if lg == nil {
					lg = slog.Default()
				}
				lg.Error("router: " + err.Error())
			})
			rt.opts.Deny(w, r, http.StatusServiceUnavailable)
			return
		}
		id, err := gateway.FromRequest(r)
		if err != nil {
			rt.opts.Deny(w, r, http.StatusUnauthorized)
			return
		}
		// The team comes only from the verified assertion's team claim,
		// and only for an app whose app.yaml declares teams, which
		// ownership.New records with gateway.RequireTeams; there is no
		// option to forget. The dev stand-in carries its own team.
		teamScoped := gateway.TeamsRequired()
		if !teamScoped && gateway.SendsTeams() {
			// The server says its gateway signs a team claim for this app,
			// yet no manifest declared teams, so every team's records would
			// be served alike. The router is built before ownership.New
			// has run, so the refusal comes with the first gated request;
			// ownership.New refuses at start-up for an app that calls it.
			rt.teamless.Do(func() {
				lg := rt.opts.Log
				if lg == nil {
					lg = slog.Default()
				}
				lg.Error("router: " + gateway.EnvSendsTeam + "=true says that the server's gateway signs a team claim for this app, but app.yaml declares no teams, so every gated request is refused. Add a teams: section and a team: column to each table under records, or remove the setting from the app's settings on the server")
			})
			rt.opts.Deny(w, r, http.StatusServiceUnavailable)
			return
		}
		if !id.Dev || !teamScoped {
			id.Team = ""
		}
		mode := rt.assert.Mode()
		if mode != gateway.AssertionOff && !id.Dev {
			a, err := rt.assert.Verify(r)
			switch {
			case err == nil:
				id.Reader = a.Reader
				if teamScoped {
					if id.Team, err = a.Team(); err != nil {
						rt.assert.Report(r, err)
						rt.opts.Deny(w, r, http.StatusUnauthorized)
						return
					}
				}
			case mode == gateway.AssertionEnforce:
				rt.opts.Deny(w, r, http.StatusUnauthorized)
				return
			default:
				rt.assert.Report(r, err)
			}
		}
		if teamScoped && !id.Dev && mode != gateway.AssertionEnforce {
			// ownership.New refuses to start in this case; this is the
			// second lock, for a router built without it.
			rt.opts.Deny(w, r, http.StatusUnauthorized)
			return
		}
		if !level.Allows(id) {
			rt.opts.Deny(w, r, http.StatusForbidden)
			return
		}
		files := teamfiles.Store()
		if (rt.opts.BindTeam || files != nil) && teamScoped && id.Team != "" && !safeMethod(r.Method) {
			if !rt.teamBound(r, id.Team) {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte("This page was opened for a different team, or was not opened from this app. Reload the page and try again.\n"))
				return
			}
		}
		ctx := verified.MarkPerson(verified.Mark(gateway.WithIdentity(r.Context(), id), id.Team), id.Email, id.Card, id.Roles)
		if files != nil && teamScoped && id.Team != "" {
			// The team's file is made on the first request of a team whose claim
			// the gateway signed, and nowhere else.
			if err := files.Ensure(ctx); err != nil {
				rt.teamFileRefused(w, r, id.Team, err)
				return
			}
			bw := &bindWriter{ResponseWriter: w, team: id.Team}
			defer bw.finish()
			w = bw
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ServeHTTP dispatches to the registered routes, through the shedder.
// Webhooks are shed like any other request: a sender retries a delivery
// that is answered 503.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !rt.sealed.Load() {
		rt.sealed.Store(true)
	}
	// The router that serves the request is the one whose mode the health
	// probes report (package serve).
	gateway.NoteRouterMode(rt.assert.Mode())
	gateway.DeleteHeader(r.Header, gateway.HeaderTenant)
	gateway.DeleteHeader(r.Header, gateway.HeaderTeam)
	if rt.opts.Frame.On() {
		w.Header().Add("Vary", "Sec-Fetch-Dest, Sec-Fetch-Mode")
		if loc, ok := rt.intoDesk(r); ok {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, loc, http.StatusSeeOther)
			return
		}
	}
	if KitPath(r.URL.Path) {
		// The kit's internal paths are served only on the internal
		// listener (package teams), never on the app's router, whatever
		// catch-all route the app registers.
		rt.opts.Deny(w, r, http.StatusNotFound)
		return
	}
	if rt.shed == nil || r.URL.Path == "/healthz" {
		rt.mux.ServeHTTP(w, r)
		return
	}
	rt.shed.serve(w, r, rt.mux)
}

// Routes returns the registered routes sorted by path then method.
func (rt *Router) Routes() []Route {
	out := append([]Route(nil), rt.routes...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Method < out[j].Method
	})
	return out
}

// Table prints the routes as "method path level" lines, for `-routes`.
func (rt *Router) Table() string {
	var b strings.Builder
	for _, r := range rt.Routes() {
		m := r.Method
		if m == "" {
			m = "*"
		}
		fmt.Fprintf(&b, "%-6s %-40s %s\n", m, r.Path, r.Level)
	}
	return b.String()
}

// KitPath reports whether path is under /_kit, which the kit keeps for its
// internal listener. The router answers 404 for every such request and
// refuses to register a route there.
func KitPath(path string) bool {
	p := strings.ToLower(path)
	return p == "/_kit" || strings.HasPrefix(p, "/_kit/")
}

// intoDesk reports where to send a top-level visit when framing is on: a
// GET or HEAD the browser marks as a document navigation, for a path that is
// not a health probe or a webhook, short enough for the desk and with no
// dot segments. Anything else, including a request without Sec-Fetch
// headers, is served as it is.
func (rt *Router) intoDesk(r *http.Request) (string, bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return "", false
	}
	if d, m := r.Header.Values("Sec-Fetch-Dest"), r.Header.Values("Sec-Fetch-Mode"); len(d) != 1 || len(m) != 1 || d[0] != "document" || m[0] != "navigate" {
		return "", false
	}
	p := r.URL.EscapedPath()
	// An escaped path over 400 characters or a query over 1024, and any
	// path that path.Clean would change (a dot segment, a doubled slash, a
	// trailing slash), is served as it is rather than sent to the desk.
	// The exclusions compare the decoded path, so a percent-encoded
	// spelling such as /%5fkit or /%68ealthz is excluded too.
	if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || KitPath(r.URL.Path) || KitPath(p) || len(p) > 400 || len(r.URL.RawQuery) > 1024 ||
		path.Clean(r.URL.Path) != r.URL.Path || strings.Contains(strings.ToLower(p), "%2e") || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "", false
	}
	if l, ok := rt.levels[r.URL.Path]; ok && l.IsWebhook() {
		return "", false
	}
	if _, pattern := rt.mux.Handler(r); pattern != "" {
		_, pp := splitPattern(pattern)
		if l, ok := rt.levels[pp]; ok && l.IsWebhook() {
			return "", false
		}
	}
	u := url.URL{Scheme: "https", Host: strings.TrimPrefix(rt.opts.Frame.Ancestor(), "https://"),
		RawPath: "/" + rt.opts.Frame.App() + p, RawQuery: r.URL.RawQuery}
	u.Path, _ = url.PathUnescape(u.RawPath)
	return u.String(), true
}

// BindField is the name of the form field that binds a form to its team, and
// BindHeader the name of the header that does the same for a fetch or an htmx
// request.
const (
	BindField  = "kit_team"
	BindHeader = "X-Kit-Team"
)

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions || m == http.MethodTrace
}

// teamBound reports whether the write names the team the gateway signed. The
// header counts when it is present. Otherwise the form field must be, in a
// urlencoded or multipart body; a body of any other kind needs the header.
func (rt *Router) teamBound(r *http.Request, team string) bool {
	if vals := r.Header.Values(BindHeader); len(vals) > 0 {
		return len(vals) == 1 && vals[0] == team
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch ct {
	case "application/x-www-form-urlencoded":
		if r.ParseForm() != nil {
			return false
		}
		vals := r.PostForm[BindField]
		return len(vals) == 1 && vals[0] == team
	case "multipart/form-data":
		if r.ParseMultipartForm(rt.opts.MaxBody) != nil {
			return false
		}
		vals := r.MultipartForm.Value[BindField]
		return len(vals) == 1 && vals[0] == team
	}
	return false
}

// TeamField returns the hidden form field that binds a form to the team of
// the request that rendered it. Put it inside every form that writes, in an
// app whose Options.BindTeam is set. It is empty for a request that names no
// team.
func TeamField(ctx context.Context) template.HTML {
	team, _ := verified.Team(ctx)
	if team == "" {
		return ""
	}
	return template.HTML(`<input type="hidden" name="` + BindField + `" value="` + template.HTMLEscapeString(team) + `">`)
}

// TeamHeaders returns the JSON object for an htmx hx-headers attribute that
// binds the request to the team of the request that rendered the page, such
// as hx-headers='{{teamHeaders}}'. It is "{}" for a request that names no team.
func TeamHeaders(ctx context.Context) string {
	team, _ := verified.Team(ctx)
	if team == "" {
		return "{}"
	}
	b, _ := json.Marshal(map[string]string{BindHeader: team})
	return string(b)
}

// teamFileRefused answers a request whose team's file could not be opened: a
// team whose migration failed, or a file that cannot be opened, is refused
// with a plain page, and the other teams are served as before.
func (rt *Router) teamFileRefused(w http.ResponseWriter, r *http.Request, team string, err error) {
	lg := rt.opts.Log
	if lg == nil {
		lg = slog.Default()
	}
	if errors.Is(err, teamstore.ErrTombstoned) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("This team has been removed.\n"))
		return
	}
	lg.Error("a team's file could not be opened", "team", team, "err", err)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Retry-After", "30")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte("Your team's records cannot be opened at the moment. Try again shortly.\n"))
}
