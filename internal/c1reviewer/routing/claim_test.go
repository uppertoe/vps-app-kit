// target: internal/c1reviewer/routing (package routing_test)
//
// The tenant comes from the verified assertion's tenant claim and from
// nothing else. These rows follow the final decision in the design note
// (option A): the guards never copy a Remote-Tenant header; a verified
// claim with no header is normal; any Remote-Tenant header is deleted and
// ignored on every route; tenancy requires enforce; a value outside the
// regex is refused with 401; and a kit-internal cache never lets two
// requests that differ only in tenant share an entry.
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

func tenantRouter(t *testing.T) (signedid.Key, *router.Router) {
	t.Helper()
	enableTenancy(t)
	k := signedid.Generate()
	rt := newRouter(t, gateway.AssertionEnforce, k, nil)
	registerEcho(rt)
	return k, rt
}

// Row: a verified tenant claim with no header is the normal case, never a
// mismatch.
func TestVerifiedClaimWithNoHeaderSetsTheTenant(t *testing.T) {
	k, rt := tenantRouter(t)
	w := serve(rt, signed(k, "GET", "/mine", ann, "user", `"alpha"`))
	if w.Code != 200 {
		t.Fatalf("%d: a verified claim with no Remote-Tenant header was refused", w.Code)
	}
	if s := decode(t, w); s.Tenant != "alpha" || len(s.Header) != 0 {
		t.Errorf("saw %+v, want tenant alpha and no header", s)
	}
}

// Row: any Remote-Tenant header is deleted and ignored on a gated route,
// whether it agrees with the claim, differs from it, is repeated, or
// arrives with no claim at all.
func TestRemoteTenantHeaderIsDeletedAndIgnoredOnGatedRoutes(t *testing.T) {
	k, rt := tenantRouter(t)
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
		if c.claim == "" {
			// Workspaces C2: with no claim the request names no
			// workspace, and an app with workspaces refuses it, whatever
			// the header says.
			if w.Code != 401 {
				t.Errorf("%s: %d, want 401: no claim names no workspace, whatever the header says", c.name, w.Code)
			}
			continue
		}
		if w.Code != 200 {
			t.Errorf("%s: %d; a Remote-Tenant header must be ignored, not compared", c.name, w.Code)
			continue
		}
		s := decode(t, w)
		if s.Tenant != c.want {
			t.Errorf("%s: tenant %q, want %q", c.name, s.Tenant, c.want)
		}
		if len(s.Header) != 0 {
			t.Errorf("%s: the handler still sees Remote-Tenant %q", c.name, s.Header)
		}
	}
}

// A header under a non-canonical key in the map (as a server that does not
// canonicalise could deliver it) is deleted too.
func TestRemoteTenantHeaderUnderOtherSpellingsIsDeleted(t *testing.T) {
	k, rt := tenantRouter(t)
	r := signed(k, "GET", "/mine", ann, "user", `"alpha"`)
	r.Header["remote-tenant"] = []string{"beta"}
	r.Header["REMOTE-TENANT"] = []string{"beta"}
	w := serve(rt, r)
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if s := decode(t, w); s.Tenant != "alpha" {
		t.Errorf("tenant %q", s.Tenant)
	}
}

// Row: public and webhook routes have no identity and no tenant, and the
// header is deleted there too.
func TestPublicAndWebhookRoutesHaveNoTenant(t *testing.T) {
	k, rt := tenantRouter(t)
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
		if s.OK || s.Tenant != "" || len(s.Header) != 0 {
			t.Errorf("%s %s: the handler saw %+v", c.method, c.path, s)
		}
	}
}

// Row: a claim outside ^[a-z][a-z0-9_-]{0,63}$, or not a string, is refused
// with 401 and logged. It is never coerced and never read as "no tenant".
func TestMalformedTenantClaimsAreRefused(t *testing.T) {
	enableTenancy(t)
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
			t.Errorf("tenant claim %s: %d %q, want 401", raw, w.Code, w.Body.String())
			continue
		}
		if logs.Len() == 0 {
			t.Errorf("tenant claim %s: refused without a log line", raw)
		}
	}
}

// Valid boundary values are admitted exactly.
func TestValidTenantClaimsAreAdmittedExactly(t *testing.T) {
	k, rt := tenantRouter(t)
	for _, tn := range []string{"a", "z", "a0", "a-", "a_", "a-b_c9", "null", "true", "a" + strings.Repeat("9", 63)} {
		w := serve(rt, signed(k, "GET", "/mine", ann, "user", `"`+tn+`"`))
		if w.Code != 200 {
			t.Errorf("tenant %q: %d", tn, w.Code)
			continue
		}
		if s := decode(t, w); s.Tenant != tn {
			t.Errorf("tenant %q read as %q", tn, s.Tenant)
		}
	}
}

// A claim spelt with escapes that decode to a valid tenant is the same
// tenant: "alpha" is alpha. Not a leak, but the stored value must be
// the decoded one, never the raw text.
func TestEscapedClaimDecodesToTheSameTenant(t *testing.T) {
	k, rt := tenantRouter(t)
	w := serve(rt, signed(k, "GET", "/mine", ann, "user", `"alpha"`))
	if w.Code == 200 {
		if s := decode(t, w); s.Tenant != "alpha" {
			t.Errorf("tenant %q", s.Tenant)
		}
	}
}

// The claim is read by its exact name. "Tenant" or "TENANT" (which a
// struct decode with encoding/json would accept) is not the claim, and a
// second "tenant" member is refused, never resolved first-wins or last-wins.
func TestTenantClaimIsReadByItsExactNameOnly(t *testing.T) {
	k, rt := tenantRouter(t)
	base := claims(ann, "user", "", time.Now())
	with := func(extra string) []byte { return append(base[:len(base)-1:len(base)-1], []byte(extra+"}")...) }
	for _, c := range []struct {
		name  string
		body  []byte
		codes []int
		want  string
	}{
		{"upper-case member only", with(`,"TENANT":"beta"`), []int{200, 401}, ""},
		{"title-case member only", with(`,"Tenant":"beta"`), []int{200, 401}, ""},
		{"exact and title-case", with(`,"tenant":"alpha","Tenant":"beta"`), []int{200, 401}, "alpha"},
		{"title-case and exact", with(`,"Tenant":"beta","tenant":"alpha"`), []int{200, 401}, "alpha"},
		{"two exact members", with(`,"tenant":"alpha","tenant":"beta"`), []int{401}, ""},
		// Workspaces C2: a nested member is no tenant claim, so the
		// request names no workspace and is refused.
		{"tenant in an unknown nested claim", with(`,"ext":{"tenant":"beta"}`), []int{401}, ""},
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
			if s := decode(t, w); s.Tenant != c.want {
				t.Errorf("%s: tenant %q, want %q", c.name, s.Tenant, c.want)
			}
		}
	}
}

// A tenant claim in an assertion that fails verification never reaches
// the identity: a forged signature, another app's assertion, an expired
// one.
func TestUnverifiedClaimsNeverSetATenant(t *testing.T) {
	k, rt := tenantRouter(t)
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

// Row: tenancy requires enforce. ownership.New already refuses to start in
// off or warn, but the router's verifier can be built separately
// (router.Options.Assertion). A router whose verifier is in warn or off
// must never take a tenant from a claim it did not enforce.
func TestRouterNotInEnforceNeverReadsTheClaim(t *testing.T) {
	enableTenancy(t)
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
			if s := decode(t, w); s.Tenant != "" {
				t.Errorf("%v, %s assertion: tenant %q from a claim the router did not enforce", mode, name, s.Tenant)
			}
		}
	}
}

// Row: no kit-internal cache of verified assertions or identities lets two
// requests that differ only in tenant share an entry. The two tokens below
// share header, subject, roles, iat, exp and jti, and differ only in the
// tenant claim (so in the payload and the signature).
func TestRequestsDifferingOnlyInTenantNeverShareAnIdentity(t *testing.T) {
	k, rt := tenantRouter(t)
	c := signedid.NewClaims(app, ann, "user", "person", time.Now())
	body := func(tn string) []byte {
		b := fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":%q,"roles":%q,"reader":%q,"iat":%d,"exp":%d,"jti":%q,"tenant":%q}`,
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
		return decode(t, w).Tenant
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

// Two tokens with the same jti but different tenants are not a replay of
// one another to be resolved from a cache: either both are admitted, each
// with its own tenant, or the second is refused. Never the first's tenant.
func TestSameJtiDifferentTenantNeverInheritsTheFirst(t *testing.T) {
	k, rt := tenantRouter(t)
	c := signedid.NewClaims(app, ann, "user", "person", time.Now())
	mk := func(tn string) string {
		return mint(k, []byte(fmt.Sprintf(`{"aud":%q,"sub":%q,"roles":"user","reader":"person","iat":%d,"exp":%d,"jti":"fixed","tenant":%q}`,
			app, ann, c.Iat, c.Exp, tn)))
	}
	for _, tn := range []string{"alpha", "beta"} {
		r := signed(k, "GET", "/mine", ann, "user", "")
		r.Header.Set(gateway.HeaderAssertion, mk(tn))
		w := serve(rt, r)
		if w.Code == 200 {
			if s := decode(t, w); s.Tenant != tn {
				t.Errorf("token for %s read as %q", tn, s.Tenant)
			}
		}
	}
}
