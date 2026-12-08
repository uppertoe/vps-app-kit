// Package tenancy serves the coordinator's lifecycle requests for an app
// that declares tenancy: how many records a tenant holds, and the deletion
// of all of them when the tenant is evicted. In the living demonstration the
// coordinator is the Front desk, and a tenant is a visitor's workspace.
//
// The handler is never mounted on the app's router. It runs on a listener
// of its own (serve.Options.Internal), which Caddy does not proxy, so it is
// reachable only from the server's internal network. Each request must carry
// the coordinator's credential, a bearer token from KIT_TENANT_TOKEN. The
// handler is not a browser API: a request that carries anything a browser or
// the proxy would add is refused. It never creates, changes or grants
// anything; its only input is a tenant identifier.
//
//	POST /_kit/tenant/usage   tenant=<id>   counts the tenant's records
//	POST /_kit/tenant/expire  tenant=<id>   deletes them, and its jobs
//
// Both answer 200 with JSON: {"tenant": "...", "tables": {...}, "total": N}.
package tenancy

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
const EnvToken = "KIT_TENANT_TOKEN"

// MinToken is the shortest token accepted, in bytes.
const MinToken = 32

// Paths the handler answers.
const (
	PathUsage  = "/_kit/tenant/usage"
	PathExpire = "/_kit/tenant/expire"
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
var ErrNoToken = errors.New("tenancy: " + EnvToken + " must hold at least 32 bytes and no white space")

// FromEnv builds the handler with the token from KIT_TENANT_TOKEN. It
// returns nil and no error when the setting is unset, so the app serves no
// lifecycle handler, and an error when it is set but too short.
func FromEnv(p *ownership.Policy, log *slog.Logger) (http.Handler, error) {
	tok, ok := os.LookupEnv(EnvToken)
	if !ok || tok == "" {
		if log != nil {
			log.Info("tenant lifecycle: off", "reason", EnvToken+" is not set")
		}
		return nil, nil
	}
	if !p.Tenanted() {
		return nil, ownership.ErrNotTenanted
	}
	return Handler(p, Options{Token: tok, Log: log})
}

// Handler serves PathUsage and PathExpire for the policy's tenanted tables.
func Handler(p *ownership.Policy, o Options) (http.Handler, error) {
	if len(o.Token) < MinToken || strings.IndexFunc(o.Token, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return nil, ErrNoToken
	}
	if p == nil {
		return nil, errors.New("tenancy: Handler needs the policy")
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
	case PathUsage:
		op = h.p.Usage
	case PathExpire:
		op = h.p.Expire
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
	tenant, ok := readTenant(w, r)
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
	u, err := op(r.Context(), tenant)
	if err != nil {
		h.o.Log.Error("tenant lifecycle failed", "op", r.URL.Path, "tenant", tenant, "err", err)
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, ownership.ErrNoTenant):
			status = http.StatusBadRequest
		case errors.Is(err, ownership.ErrChildElsewhere):
			// Retrying will not help until the records are corrected.
			status = http.StatusConflict
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	h.o.Log.Info("tenant lifecycle", "op", r.URL.Path, "tenant", tenant, "total", u.Total)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Tenant string           `json:"tenant"`
		Tables map[string]int64 `json:"tables"`
		Total  int64            `json:"total"`
	}{tenant, u.Tables, u.Total})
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

// readTenant reads the one tenant field from a small form body. The query
// string must be empty, and the field must appear exactly once.
func readTenant(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		return "", false
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return "", false
	}
	v, err := url.ParseQuery(string(b))
	if err != nil || len(v) != 1 || len(v["tenant"]) != 1 {
		return "", false
	}
	t := v["tenant"][0]
	return t, gateway.ValidTenant(t)
}
