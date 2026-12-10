package testkit

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/router"
)

// Signer signs each request testkit sends with an assertion, as the gateway
// does, so that the matrix runs against an app that checks the gateway's
// signed identity in enforce mode. Make one with SignedIdentity.
type Signer struct {
	key signedid.Key
	app string
}

// SignedIdentity makes a signing key for the app named app (app.yaml's
// name), publishes it in a key set file in the test's temporary directory,
// and sets GATEWAY_ASSERTION=enforce, GATEWAY_SIGNING_KEYS_FILE and
// GATEWAY_SENDS_TEAM=true for the rest of the test. Call it before the app builds its router, and pass the
// result as Options.Signer: every request then carries a valid assertion,
// and testkit adds the refusals to every admitted action (no assertion, a
// forged signature, another app's assertion, an expired one, and headers
// that differ from it).
//
// It uses t.Setenv, so the test cannot run in parallel.
func SignedIdentity(t *testing.T, app string) *Signer {
	t.Helper()
	k := signedid.Generate()
	path := filepath.Join(t.TempDir(), "signing-keys.pub")
	if err := os.WriteFile(path, []byte("# testkit's key\n"+k.Line()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gateway.ForgetKeysFile(path) })
	t.Setenv(gateway.EnvAssertion, "enforce")
	t.Setenv(gateway.EnvSigningKeysFile, path)
	// A server sets the team setting only for an app that declares teams,
	// so the test does the same: it sets it when the app's app.yaml, found
	// from the test's folder upwards, declares teams, and clears it
	// otherwise.
	sends := ""
	if declaresTeams() {
		sends = "true"
	}
	t.Setenv(gateway.EnvSendsTeam, sends)
	//lint:ignore SA1019 the old name is cleared as well, until v0.30.0
	t.Setenv(gateway.EnvSendsTenant, "") // retired-term-ok: deprecated alias
	return &Signer{key: k, app: app}
}

// Sign adds the assertion of the identity headers r already carries,
// replacing any assertion it had. The gateway sends the team only inside
// the assertion; testkit's Identity.Sign passes it here in Remote-Tenant,
// which Sign moves into the team claim. The router deletes that header
// whatever it holds, and testkit then sets it to another team to prove
// so.
func (s *Signer) Sign(r *http.Request) {
	sub := r.Header.Get(gateway.HeaderUser)
	team := r.Header.Get(gateway.HeaderTenant)
	r.Header.Set(gateway.HeaderAssertion, s.mintTeam(s.app, sub, r.Header.Get(gateway.HeaderRoles), team, time.Now()))
}

func (s *Signer) mint(aud, sub, roles string, at time.Time) string {
	return s.mintTeam(aud, sub, roles, "", at)
}

// mintTeam signs the team in both the team and the tenant claim, as
// Interlock does during the rename.
func (s *Signer) mintTeam(aud, sub, roles, team string, at time.Time) string {
	return s.mintClaims(aud, sub, roles, team, team, at)
}

func (s *Signer) mintClaims(aud, sub, roles, team, tenant string, at time.Time) string {
	c := signedid.NewClaims(aud, sub, roles, signedid.ReaderFor(sub), at)
	c.Team, c.Tenant = team, tenant
	return s.key.Mint(c)
}

// teamTamperings are the signed team claims an app that declares
// teams must refuse with 401: values the gateway never signs, which a
// key leak or a gateway fault could produce. An app without teams never
// reads the claim, so they are tried only on an app with teams. The
// tenant claim is the team claim's name before Interlock's rename.
var teamTamperings = []struct {
	what         string
	team, tenant string
}{
	{"with a signed team claim that begins with a digit", "0100", "0100"},
	{"with a signed team claim in capitals", "Team-A", "Team-A"},
	{"with a signed team claim of 65 characters", "t" + strings.Repeat("a", 64), "t" + strings.Repeat("a", 64)},
	{"with a signed team claim holding a separator", "team-a\x1fx", "team-a\x1fx"},
	{"with a signed team claim holding Caddy's placeholder", "{http.reverse_proxy.header.Remote-Tenant}", "{http.reverse_proxy.header.Remote-Tenant}"},
	{"with a signed team claim alone that is not a team identifier", "Team-A", ""},
	{"with a signed tenant claim alone that is not a team identifier", "", "Team-A"},
	{"with a signed team claim that differs from the tenant claim", "team-a", "team-b"},
	{"with a valid signed team claim and a malformed tenant claim", "team-a", "Team-A"},
	{"with a malformed signed team claim and a valid tenant claim", "Team-A", "team-a"},
}

// tamperings are the changes to a signed request that the app must refuse
// with 401, by what each does.
var tamperings = []struct {
	what  string
	apply func(s *Signer, r *http.Request)
}{
	{"with no signed identity assertion", func(_ *Signer, r *http.Request) { r.Header.Del(gateway.HeaderAssertion) }},
	{"with a forged signature on its assertion", func(s *Signer, r *http.Request) {
		parts := strings.Split(r.Header.Get(gateway.HeaderAssertion), ".")
		sig := []byte(parts[2])
		// Change the first character, which changes the first byte of
		// the signature and keeps the encoding canonical.
		if sig[0] == 'A' {
			sig[0] = 'B'
		} else {
			sig[0] = 'A'
		}
		r.Header.Set(gateway.HeaderAssertion, parts[0]+"."+parts[1]+"."+string(sig))
	}},
	{"with an assertion issued for another app", func(s *Signer, r *http.Request) {
		r.Header.Set(gateway.HeaderAssertion, s.mint(s.app+"-other", r.Header.Get(gateway.HeaderUser), r.Header.Get(gateway.HeaderRoles), time.Now()))
	}},
	{"with an expired assertion", func(s *Signer, r *http.Request) {
		r.Header.Set(gateway.HeaderAssertion, s.mint(s.app, r.Header.Get(gateway.HeaderUser), r.Header.Get(gateway.HeaderRoles), time.Now().Add(-10*time.Minute)))
	}},
	{"with identity headers that differ from its assertion", func(_ *Signer, r *http.Request) {
		if roles := r.Header.Get(gateway.HeaderRoles); roles != "" {
			r.Header.Set(gateway.HeaderRoles, roles+",tampered")
		}
	}},
}

// tampered sends an admitted request again with each tampering, when the
// matrix runs signed, and fails any that the app does not refuse with 401.
// A route that admits visitors is left out.
func (r *runner) tampered(t *testing.T, what string, who Identity, a Action, target string) {
	t.Helper()
	s := r.o.Signer
	if s == nil || who.Key == Anonymous {
		return
	}
	build := func() (*http.Request, string) {
		marker := r.newMarker()
		return a.request(target, marker), marker
	}
	send := func(req *http.Request, marker, description string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return r.sendProbe(t, what+" "+description, who, a, target, marker, req, want)
	}

	// A public route accepts unsigned requests. Only a refusal establishes
	// that the action needs the identity whose signature we are testing.
	probe, marker := build()
	if isWrite(probe) && probe.Header.Get("Origin") == "" {
		probe.Header.Set("Origin", r.o.Origin)
	}
	if allowed(send(probe, marker, "without an identity", 0).Code) {
		return
	}
	if r.o.TeamStore != nil && who.Team != "" && isWrite(probe) {
		stale, marker := build()
		stale.Header.Set(router.BindHeader, otherTeam(who))
		who.Sign(stale)
		s.Sign(stale)
		r.prepareWrite(t, who, stale)
		send(stale, marker, "with a page opened for another team", http.StatusConflict)
	}
	for _, tm := range tamperings {
		req, marker := build()
		who.Sign(req)
		s.Sign(req)
		r.prepareWrite(t, who, req)
		tm.apply(s, req)
		send(req, marker, tm.what, http.StatusUnauthorized)
	}
	if !r.o.Manifest.TeamScoped() {
		return
	}
	for _, tm := range teamTamperings {
		req, marker := build()
		who.Sign(req)
		r.prepareWrite(t, who, req)
		req.Header.Set(gateway.HeaderAssertion, s.mintClaims(s.app, req.Header.Get(gateway.HeaderUser), req.Header.Get(gateway.HeaderRoles), tm.team, tm.tenant, time.Now()))
		send(req, marker, tm.what, http.StatusUnauthorized)
	}
}

// sendProbe checks what the request disclosed or changed even when the
// router returned the expected refusal. want is zero for the unsigned probe
// that determines whether the route is public.
func (r *runner) sendProbe(t *testing.T, what string, who Identity, a Action, target, marker string, req *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	writing := r.o.TeamStore != nil && isWrite(req)
	var before [2]string
	if writing && a.kind == onRecord {
		before = r.probeRows(t, a.table, target)
	}

	w := r.send(req)
	r.baselineKept(t, who, req)
	if allowed(w.Code) {
		if want != 0 {
			fail(t, "%s answered %d; the request must be refused with %d", what, w.Code, want)
		}
		return w
	}

	r.leaks(t, what, who, a.table, No, w)
	if writing {
		switch a.kind {
		case onRecord:
			if before != r.probeRows(t, a.table, target) {
				fail(t, "%s answered %d but changed the record in %s", what, w.Code, a.table)
			}
		case onCreate, onCreateUnder, onCreateOnBehalf:
			if _, saved := r.saved(t, a.table, marker, target); saved {
				fail(t, "%s answered %d but saved the record in %s", what, w.Code, a.table)
			}
		}
	}
	if want != 0 && w.Code != want {
		t.Errorf("matrix fixture: %s answered %d, expected %d", what, w.Code, want)
	} else if want == 0 && !refusal(w.Code) {
		t.Errorf("matrix fixture: %s answered %d, expected an access refusal", what, w.Code)
	}
	return w
}

// declaresTeams reports whether the app.yaml nearest the test's folder,
// looking upwards, declares teams. It reports false when none is found or
// it does not load; ownership.New then refuses a team app with the message
// that names the setting.
func declaresTeams() bool {
	dir, err := os.Getwd()
	if err != nil {
		return false
	}
	for range 8 {
		if m, err := manifest.Load(filepath.Join(dir, "app.yaml")); err == nil {
			return m.TeamScoped()
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return false
}
