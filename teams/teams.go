// Package teams serves the coordinator's lifecycle requests for an app
// that declares teams: how many records a team holds, and the deletion
// of all of them when the team is evicted. In the living demonstration the
// coordinator is the Front desk, and a team is the people sharing one
// visitor's demonstration.
//
// The handler is never mounted on the app's router. It runs on a listener
// of its own (serve.Options.Internal), which Caddy does not proxy, so it is
// reachable only from the server's internal network. Each request must carry
// the coordinator's credential, a bearer token from KIT_TEAM_TOKEN, or KIT_TENANT_TOKEN as it
// was called before the rename. The
// handler is not a browser API: a request that carries anything a browser or
// the proxy would add is refused. It never creates, changes or grants
// anything; its only input is a team identifier.
//
//	POST /_kit/team/usage   team=<id>   counts the team's records
//	POST /_kit/team/expire  team=<id>   deletes them, and its jobs
//
// Both answer 200 with JSON: {"team": "...", "tenant": "...", "tables": {...},
// "total": N}. The handler still answers the paths /_kit/tenant/usage and
// /_kit/tenant/expire, reads the form field tenant in place of team, and
// repeats the team as tenant in its answer, for a coordinator written before
// the rename.
package teams

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// EnvToken names the setting holding the coordinator's credential. With it
// unset, the app serves no lifecycle handler at all.
const EnvToken = "KIT_TEAM_TOKEN"

// EnvTokenTenant is the setting's name before the rename, read when EnvToken // retired-term-ok: deprecated alias, removed in v0.30.0
// is unset.
//
// Deprecated: use EnvToken. Removed in v0.30.0.
const EnvTokenTenant = "KIT_TENANT_TOKEN" // retired-term-ok: deprecated alias, removed in v0.30.0

// MinToken is the shortest token accepted, in bytes.
const MinToken = 32

// Paths the handler answers.
const (
	PathUsage  = "/_kit/team/usage"
	PathExpire = "/_kit/team/expire"
	// PathClear removes the tombstone that expiring a team leaves, for an app
	// whose teams keep their records in files, so that the team can be created
	// again. Expire writes the tombstone, and only this path clears it.
	PathClear = "/_kit/team/clear"
)

// The paths the handler answered before the rename. It still answers them,
// exactly as it answers PathUsage and PathExpire.
//
// Deprecated: use PathUsage and PathExpire. Removed in v0.30.0.
const (
	PathUsageTenant  = "/_kit/tenant/usage"  // retired-term-ok: deprecated alias, removed in v0.30.0
	PathExpireTenant = "/_kit/tenant/expire" // retired-term-ok: deprecated alias, removed in v0.30.0
)

// maxBody caps a request's body.
const maxBody = 1 << 10

// Options configure Handler.
type Options struct {
	// Token is the coordinator's credential. It must be at least MinToken
	// bytes.
	Token string
	// Log receives one line per request, never the token. Default
	// slog.Default().
	Log *slog.Logger
	// Wait bounds how long a request waits for another expiry to finish.
	// Default ten seconds.
	Wait time.Duration
}

// ErrNoToken means the token is missing, too short or holds white space, so
// the handler cannot be served.
var ErrNoToken = errors.New("teams: " + EnvToken + " must hold at least 32 bytes and no white space")

// FromEnv builds the handler with the token from KIT_TEAM_TOKEN, or from
// KIT_TENANT_TOKEN when that is unset. It
// returns nil and no error when the setting is unset, so the app serves no
// lifecycle handler, and an error when it is set but too short.
func FromEnv(p *ownership.Policy, log *slog.Logger) (http.Handler, error) {
	tok, ok := os.LookupEnv(EnvToken)
	if !ok || tok == "" {
		tok, ok = os.LookupEnv(EnvTokenTenant) // retired-term-ok: deprecated alias, removed in v0.30.0
	}
	if !ok || tok == "" {
		if log != nil {
			log.Info("team lifecycle: off", "reason", EnvToken+" is not set")
		}
		return nil, nil
	}
	if !p.TeamScoped() {
		return nil, ownership.ErrNotTeamScoped
	}
	return Handler(p, Options{Token: tok, Log: log})
}

// Handler serves PathUsage and PathExpire for the policy's team-scoped tables.
func Handler(p *ownership.Policy, o Options) (http.Handler, error) {
	if len(o.Token) < MinToken || strings.IndexFunc(o.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return nil, ErrNoToken
	}
	if p == nil {
		return nil, errors.New("teams: Handler needs the policy")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Wait <= 0 {
		o.Wait = 10 * time.Second
	}
	h := &handler{p: p, o: o, slot: make(chan struct{}, 1), want: sha256.Sum256([]byte(o.Token))}
	return h, nil
}

type handler struct {
	p    *ownership.Policy
	o    Options
	slot chan struct{}
	// want is the token's digest. Comparing digests of the same length in
	// constant time tells a caller nothing about the token, not even its
	// length.
	want [sha256.Size]byte
}

// refused lists the headers a browser or the proxy adds, which the
// coordinator, calling container to container, never sends.
var refused = []string{"Origin", "Cookie", "Referer", "Upgrade-Insecure-Requests", "Via", "X-Real-IP", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded",
	gateway.HeaderAssertion, gateway.HeaderUser, gateway.HeaderEmail, gateway.HeaderRoles, gateway.HeaderGroups, gateway.HeaderTenant, gateway.HeaderTeam,
	gateway.HeaderReader, "Remote-Name"}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var op func(context.Context, string) (ownership.Usage, error)
	switch r.URL.Path {
	case PathUsage, PathUsageTenant:
		op = h.p.Usage
	case PathExpire, PathExpireTenant:
		op = h.p.Expire
	case PathClear:
		op = h.p.Clear
	default:
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.authorised(r) {
		http.Error(w, "unauthorised", http.StatusUnauthorized)
		return
	}
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "sec-") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}
	for _, name := range refused {
		for k := range r.Header {
			if strings.EqualFold(k, name) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
	}
	team, ok := readTeam(w, r)
	if !ok {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	select {
	case h.slot <- struct{}{}:
		defer func() { <-h.slot }()
	case <-time.After(h.o.Wait):
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	case <-r.Context().Done():
		return
	}
	u, err := op(r.Context(), team)
	if err != nil {
		h.o.Log.Error("team lifecycle failed", "op", r.URL.Path, "team", team, "err", err)
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ownership.ErrNoTeam):
			status = http.StatusBadRequest
		case errors.Is(err, ownership.ErrNotTeamFiles):
			status = http.StatusNotFound
		case errors.Is(err, ownership.ErrChildElsewhere):
			// Retrying will not help until the records are corrected.
			status = http.StatusConflict
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	h.o.Log.Info("team lifecycle", "op", r.URL.Path, "team", team, "total", u.Total)
	w.Header().Set("Content-Type", "application/json")
	// The answer names the team twice, as team and as tenant, so that a
	// coordinator written before the rename keeps working.
	_ = json.NewEncoder(w).Encode(struct {
		Team   string           `json:"team"`
		Tenant string           `json:"tenant"`
		Tables map[string]int64 `json:"tables"`
		Total  int64            `json:"total"`
	}{team, team, u.Tables, u.Total})
}

// authorised compares the bearer token in constant time. Exactly one
// Authorization header is accepted, spelt "Bearer <token>".
func (h *handler) authorised(r *http.Request) bool {
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 {
		return false
	}
	tok, ok := strings.CutPrefix(vals[0], "Bearer ")
	if !ok {
		return false
	}
	got := sha256.Sum256([]byte(tok))
	return subtle.ConstantTimeCompare(got[:], h.want[:]) == 1
}

// readTeam reads the one team field from a small form body. The query
// string must be empty, and the field must appear exactly once.
func readTeam(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		return "", false
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return "", false
	}
	v, err := url.ParseQuery(string(b))
	// The field is called team, or tenant by a coordinator written before the
	// rename. Exactly one of the two must appear, once.
	field := "team"
	if len(v["tenant"]) > 0 {
		field = "tenant"
	}
	if err != nil || len(v) != 1 || len(v[field]) != 1 {
		return "", false
	}
	t := v[field][0]
	return t, gateway.ValidTeam(t)
}
