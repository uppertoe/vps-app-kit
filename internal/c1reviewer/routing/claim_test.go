// target: internal/c1reviewer/routing (package routing_test)
//
// The team comes from the verified assertion's team claim and from
// nothing else. These rows follow the final decision in the design note
// (option A): the guards never copy a Remote-Tenant header; a verified
// claim with no header is normal; any Remote-Tenant header is deleted and
// ignored on every route; teams requires enforce; a value outside the
// regex is refused with 401; and a kit-internal cache never lets two
// requests that differ only in team share an entry.
package routing_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/router"
)

const ann = "ann@example.org"

func teamRouter(t *testing.T) (signedid.Key, *router.Router) {
	t.Helper()
	enableTeams(t)
	k := signedid.Generate()
	rt := newRouter(t, gateway.AssertionEnforce, k, nil)
	registerEcho(rt)
	return k, rt
}

// Row: a verified team claim with no header is the normal case, never a
// mismatch.
func TestVerifiedClaimWithNoHeaderSetsTheTeam(t *testing.T) {
	k, rt := teamRouter(t)
	w := serve(rt, signed(k, "GET", "/mine", ann, "user", `"alpha"`))
	if w.Code != 200 {
		t.Fatalf("%d: a verified claim with no Remote-Tenant header was refused", w.Code)
	}
	if s := decode(t, w); s.Team != "alpha" || len(s.Header) != 0 {
		t.Errorf("saw %+v, want team alpha and no header", s)
	}
}

// Row: any Remote-Tenant header is deleted and ignored on a gated route,
// whether it agrees with the claim, differs from it, is repeated, or
// arrives with no claim at all.
func TestRemoteTeamHeaderIsDeletedAndIgnoredOnGatedRoutes(t *testing.T) {
	k, rt := teamRouter(t)
	for _, c := range []struct {
		name    string
		claim   string
		headers []string
		want    string
	}{
		{"header equal to the claim", `"alpha"`, []string{"alpha"}, "alpha"},
		{"header differing from the claim", `"alpha"`, []string{"beta"}, "alpha"},
		{"header repeated", `"alpha"`, []string{"beta", "alpha"}, "alpha"},
		{"header repeated, other order", `"alpha"`, []string{"alpha", "beta"}, "alpha"},
		{"header with no claim", "", []string{"beta"}, ""},
		{"header empty with no claim", "", []string{""}, ""},
		{"header upper case", `"alpha"`, []string{"ALPHA"}, "alpha"},
	} {
		r := signed(k, "GET", "/mine", ann, "user", c.claim)
		for _, h := range c.headers {
			r.Header.Add(gateway.HeaderTenant, h)
		}
		w := serve(rt, r)
		if w.Code != 200 {
			t.Errorf("%s: %d; a Remote-Tenant header must be ignored, not compared", c.name, w.Code)
			continue
		}
		s := decode(t, w)
		if s.Team != c.want {
			t.Errorf("%s: team %q, want %q", c.name, s.Team, c.want)
		}
		if len(s.Header) != 0 {
			t.Errorf("%s: the handler still sees Remote-Tenant %q", c.name, s.Header)
		}
	}
}

// A header under a non-canonical key in the map (as a server that does not
// canonicalise could deliver it) is deleted too.
func TestRemoteTeamHeaderUnderOtherSpellingsIsDeleted(t *testing.T) {
	k, rt := teamRouter(t)
	r := signed(k, "GET", "/mine", ann, "user", `"alpha"`)
	r.Header["remote-tenant"] = []string{"beta"}
	r.Header["REMOTE-TENANT"] = []string{"beta"}
	w := serve(rt, r)
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if s := decode(t, w); s.Team != "alpha" {
		t.Errorf("team %q", s.Team)
	}
}

// Row: public and webhook routes have no identity and no team, and the
// header is deleted there too.
func TestPublicAndWebhookRoutesHaveNoTeam(t *testing.T) {
	k, rt := teamRouter(t)
	for _, c := range []struct{ method, path string }{{"GET", "/"}, {"POST", "/hooks/delivery"}} {
		r := signed(k, c.method, c.path, ann, "user", `"alpha"`)
		r.Header.Add(gateway.HeaderTenant, "beta")
		if c.method == "POST" {
			signGitHub(r)
		}
		w := serve(rt, r)
		if w.Code != 200 {
			t.Errorf("%s %s: %d; the route should have reached the handler", c.method, c.path, w.Code)
			continue
		}
		s := decode(t, w)
		if s.OK || s.Team != "" || len(s.Header) != 0 {
			t.Errorf("%s %s: the handler saw %+v", c.method, c.path, s)
		}
	}
}

// Row: a claim outside ^[a-z][a-z0-9_-]{0,63}$, or not a string, is refused
// with 401 and logged. It is never coerced and never read as "no team".
func TestMalformedTeamClaimsAreRefused(t *testing.T) {
	enableTeams(t)
	k := signedid.Generate()
	for _, raw := range []string{
		`null`, `""`, `5`, `0`, `1e2`, `true`, `false`, `["alpha"]`, `[]`, `{"name":"alpha"}`, `{}`,
		`"Alpha"`, `"ALPHA"`, `"` + strings.Repeat("a", 65) + `"`, `"1abc"`, `"100"`, `"0100"`, `"1e2"`,
		`"-alpha"`, `"_alpha"`, `"a:b"`, `"a/b"`, `"a.b"`, `"a b"`, `"a|b"`, `"a,b"`, `"a@b"`,
		`"alpha\u0000"`, `"a\u0000b"`, `"alpha\n"`, `" alpha"`, `"alpha "`, `"\talpha"`,
		`"аlpha"` /* Cyrillic а */, `"ａlpha"` /* fullwidth a */, `"alpha\u200b"`, /* zero width space */
		`"alphá"` /* combining acute */, `"K"` /* Kelvin sign, folds to k */, `"ı"`, /* dotless i */
	} {
		var logs bytes.Buffer
		rt := newRouter(t, gateway.AssertionEnforce, k, slog.New(slog.NewTextHandler(&logs, nil)))
		registerEcho(rt)
		w := serve(rt, signed(k, "GET", "/mine", ann, "user", raw))
		if w.Code != http.StatusUnauthorized {
			t.Errorf("team claim %s: %d %q, want 401", raw, w.Code, w.Body.String())
			continue
		}
		if logs.Len() == 0 {
			t.Errorf("team claim %s: refused without a log line", raw)
		}
	}
}

// Valid boundary values are admitted exactly.
func TestValidTeamClaimsAreAdmittedExactly(t *testing.T) {
	k, rt := teamRouter(t)
	for _, tn := range []string{"a", "z", "a0", "a-", "a_", "a-b_c9", "null", "true", "a" + strings.Repeat("9", 63)} {
		w := serve(rt, signed(k, "GET", "/mine", ann, "user", `"`+tn+`"`))
		if w.Code != 200 {
			t.Errorf("team %q: %d", tn, w.Code)
			continue
		}
		if s := decode(t, w); s.Team != tn {
			t.Errorf("team %q read as %q", tn, s.Team)
		}
	}
}

// A claim spelt with escapes that decode to a valid team is the same
// team: "alpha" is alpha. Not a leak, but the stored value must be
// the decoded one, never the raw text.
func TestEscapedClaimDecodesToTheSameTeam(t *testing.T) {
	k, rt := teamRouter(t)
	w := serve(rt, signed(k, "GET", "/mine", ann, "user", `"alpha"`))
	if w.Code == 200 {
		if s := decode(t, w); s.Team != "alpha" {
			t.Errorf("team %q", s.Team)
		}
	}
}

// The claim is read by its exact name. "Team" or "TEAM" (which a
// struct decode with encoding/json would accept) is not the claim, and a
// second "team" member is refused, never resolved first-wins or last-wins.
func TestTeamClaimIsReadByItsExactNameOnly(t *testing.T) {
	k, rt := teamRouter(t)
	base := claims(ann, "user", "", time.Now())
	with := func(extra string) []byte { return append(base[:len(base)-1:len(base)-1], []byte(extra+"}")...) }
	for _, c := range []struct {
		name  string
		body  []byte
		codes []int
		want  string
	}{
		{"upper-case member only", with(`,"TEAM":"beta"`), []int{200, 401}, ""},
		{"title-case member only", with(`,"Team":"beta"`), []int{200, 401}, ""},
		{"exact and title-case", with(`,"team":"alpha","Team":"beta"`), []int{200, 401}, "alpha"},
		{"title-case and exact", with(`,"Team":"beta","team":"alpha"`), []int{200, 401}, "alpha"},
		{"two exact members", with(`,"team":"alpha","team":"beta"`), []int{401}, ""},
		{"team in an unknown nested claim", with(`,"ext":{"team":"beta"}`), []int{200}, ""},
	} {
		r := signed(k, "GET", "/mine", ann, "user", "")
		r.Header.Set(gateway.HeaderAssertion, mint(k, c.body))
		w := serve(rt, r)
		ok := false
		for _, code := range c.codes {
			ok = ok || w.Code == code
		}
		if !ok {
			t.Errorf("%s: %d, want one of %v", c.name, w.Code, c.codes)
			continue
		}
		if w.Code == 200 {
			if s := decode(t, w); s.Team != c.want {
				t.Errorf("%s: team %q, want %q", c.name, s.Team, c.want)
			}
		}
	}
}

// A team claim in an assertion that fails verification never reaches
// the identity: a forged signature, another app's assertion, an expired
// one.
func TestUnverifiedClaimsNeverSetATeam(t *testing.T) {
	k, rt := teamRouter(t)
	stranger := signedid.Generate()
	for name, tok := range map[string]string{
		"forged":      mint(stranger, claims(ann, "user", `"alpha"`, time.Now())),
		"expired":     mint(k, claims(ann, "user", `"alpha"`, time.Now().Add(-time.Hour))),
		"another app": k.MintRaw(`{"alg":"EdDSA","typ":"JWT","kid":"`+k.KID+`"}`, []byte(strings.Replace(string(claims(ann, "user", `"alpha"`, time.Now())), `"aud":"`+app+`"`, `"aud":"payroll"`, 1))),
	} {
		r := signed(k, "GET", "/mine", ann, "user", "")
		r.Header.Set(gateway.HeaderAssertion, tok)
		if w := serve(rt, r); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, w.Code)
		}
	}
}

// Row: teams requires enforce. ownership.New already refuses to start in
// off or warn, but the router's verifier can be built separately
// (router.Options.Assertion). A router whose verifier is in warn or off
// must never take a team from a claim it did not enforce.
func TestRouterNotInEnforceNeverReadsTheClaim(t *testing.T) {
	enableTeams(t)
	k, stranger := signedid.Generate(), signedid.Generate()
	for _, mode := range []gateway.AssertionMode{gateway.AssertionOff, gateway.AssertionWarn} {
		rt := newRouter(t, mode, k, nil)
		registerEcho(rt)
		for name, signer := range map[string]signedid.Key{"valid": k, "forged": stranger} {
			r := signed(signer, "GET", "/mine", ann, "user", `"alpha"`)
			r.Header.Set(gateway.HeaderTenant, "beta")
			w := serve(rt, r)
			if w.Code != 200 {
				continue // refusing is safe
			}
			if s := decode(t, w); s.Team != "" {
				t.Errorf("%v, %s assertion: team %q from a claim the router did not enforce", mode, name, s.Team)
			}
		}
	}
}

// Row: no kit-internal cache of verified assertions or identities lets two
// requests that differ only in team share an entry. The two tokens below
// share header, subject, roles, iat, exp and jti, and differ only in the
// team claim (so in the payload and the signature).
func TestRequestsDifferingOnlyInTeamNeverShareAnIdentity(t *testing.T) {
	k, rt := teamRouter(t)
	c := signedid.NewClaims(app, ann, "user", "person", time.Now())
	body := func(tn string) []byte {
		b := fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":%q,"roles":%q,"reader":%q,"iat":%d,"exp":%d,"jti":%q,"team":%q}`,
			c.Iss, c.Aud, c.Sub, c.Roles, c.Reader, c.Iat, c.Exp, c.Jti, tn)
		return []byte(b)
	}
	tokA, tokB := mint(k, body("alpha")), mint(k, body("beta"))
	send := func(tok string) string {
		r := signed(k, "GET", "/mine", ann, "user", "")
		r.Header.Set(gateway.HeaderAssertion, tok)
		w := serve(rt, r)
		if w.Code != 200 {
			return fmt.Sprintf("status %d", w.Code)
		}
		return decode(t, w).Team
	}
	// Sequentially, each order.
	for i := 0; i < 3; i++ {
		if got := send(tokA); got != "alpha" {
			t.Fatalf("round %d: the alpha token read as %q", i, got)
		}
		if got := send(tokB); got != "beta" {
			t.Fatalf("round %d: the beta token read as %q", i, got)
		}
	}
	// Concurrently.
	var wg sync.WaitGroup
	errs := make(chan string, 200)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok, want := tokA, "alpha"
			if i%2 == 1 {
				tok, want = tokB, "beta"
			}
			if got := send(tok); got != want {
				errs <- fmt.Sprintf("request %d read as %q, want %q", i, got, want)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

// Two tokens with the same jti but different teams are not a replay of
// one another to be resolved from a cache: either both are admitted, each
// with its own team, or the second is refused. Never the first's team.
func TestSameJtiDifferentTeamNeverInheritsTheFirst(t *testing.T) {
	k, rt := teamRouter(t)
	c := signedid.NewClaims(app, ann, "user", "person", time.Now())
	mk := func(tn string) string {
		return mint(k, []byte(fmt.Sprintf(`{"aud":%q,"sub":%q,"roles":"user","reader":"person","iat":%d,"exp":%d,"jti":"fixed","team":%q}`,
			app, ann, c.Iat, c.Exp, tn)))
	}
	for _, tn := range []string{"alpha", "beta"} {
		r := signed(k, "GET", "/mine", ann, "user", "")
		r.Header.Set(gateway.HeaderAssertion, mk(tn))
		w := serve(rt, r)
		if w.Code == 200 {
			if s := decode(t, w); s.Team != tn {
				t.Errorf("token for %s read as %q", tn, s.Team)
			}
		}
	}
}
