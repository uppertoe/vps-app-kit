package gateway_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// The team travels only as the assertion's team claim. An absent claim
// means no team; a present one must be a team identifier, and anything
// else, null and "" included, answers ErrBadTeam rather than no team.
func TestAssertionTeamClaim(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	header := `{"alg":"EdDSA","typ":"JWT","kid":"` + k.KID + `"}`
	withTeam := func(raw string) string {
		var m map[string]any
		b, _ := json.Marshal(signedid.NewClaims("notes", "ann@example.org", "user", "person", now))
		_ = json.Unmarshal(b, &m)
		body, _ := json.Marshal(m)
		if raw != "" {
			body = []byte(strings.TrimSuffix(string(body), "}") + `,"team":` + raw + `}`)
		}
		return k.MintRaw(header, body)
	}
	for _, c := range []struct {
		raw, want string
		bad       bool
	}{
		{raw: "", want: ""},
		{raw: `"w0123456789abcdefghijklmnop"`, want: "w0123456789abcdefghijklmnop"},
		{raw: `"team-a"`, want: "team-a"},
		{raw: `null`, bad: true},
		{raw: `""`, bad: true},
		{raw: `100`, bad: true},
		{raw: `["team-a"]`, bad: true},
		{raw: `{"id":"team-a"}`, bad: true},
		{raw: `"0100"`, bad: true},
		{raw: `"1e2"`, bad: true},
		{raw: `"Team-A"`, bad: true},
		{raw: `"inf"`, bad: true},
		{raw: `"` + "t" + strings.Repeat("a", 64) + `"`, bad: true},
		{raw: `"team-a\u001fx"`, bad: true},
		{raw: `"team-a\u0000"`, bad: true},
		{raw: `"team‐a"`, bad: true},
		{raw: `"{http.reverse_proxy.header.Remote-Tenant}"`, bad: true},
	} {
		r := request("ann@example.org", "user", withTeam(c.raw))
		a, err := v.Verify(r)
		if err != nil {
			t.Fatalf("%s: Verify: %v", c.raw, err)
		}
		got, err := a.Team()
		switch {
		case c.bad && !errors.Is(err, gateway.ErrBadTeam):
			t.Errorf("%s: Team() = %q, %v; want ErrBadTeam", c.raw, got, err)
		case !c.bad && (err != nil || got != c.want):
			t.Errorf("%s: Team() = %q, %v; want %q", c.raw, got, err, c.want)
		}
	}
}

// A verified team claim with no Remote-Tenant header is the normal case,
// never a mismatch, and a Remote-Tenant header is never compared with the
// claim: the router deletes it.
func TestAssertionTeamNeedsNoHeader(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	c := signedid.NewClaims("notes", "ann@example.org", "user", "person", now)
	c.Team = "team-a"
	for _, hdr := range []string{"", "team-b", "{http.reverse_proxy.header.Remote-Tenant}"} {
		r := request("ann@example.org", "user", k.Mint(c))
		if hdr != "" {
			r.Header.Set(gateway.HeaderTenant, hdr)
		}
		a, err := v.Verify(r)
		if err != nil {
			t.Fatalf("header %q: %v", hdr, err)
		}
		if got, err := a.Team(); err != nil || got != "team-a" {
			t.Fatalf("header %q: Team() = %q, %v", hdr, got, err)
		}
	}
}

// The team claim is read first and the tenant claim, the team claim's name
// before Interlock's rename, is the fallback while Interlock signs both.
// Both present and equal is the normal transition case. Both present and
// different is refused, as ErrTeamClaimsDiffer, which is an ErrBadTeam: the
// person is never read as in no team.
func TestAssertionTeamAndTenantClaims(t *testing.T) {
	k := signedid.Generate()
	header := `{"alg":"EdDSA","typ":"JWT","kid":"` + k.KID + `"}`
	v := verifier(t, gateway.AssertionEnforce, k)
	for _, c := range []struct {
		name, team, tenant, want string
		bad, differ              bool
	}{
		{name: "neither"},
		{name: "team only", team: `"team-a"`, want: "team-a"},
		{name: "tenant only", tenant: `"team-a"`, want: "team-a"},
		{name: "both equal", team: `"team-a"`, tenant: `"team-a"`, want: "team-a"},
		{name: "both different", team: `"team-a"`, tenant: `"team-b"`, bad: true, differ: true},
		{name: "team valid, tenant malformed", team: `"team-a"`, tenant: `"Team-A"`, bad: true, differ: true},
		{name: "team malformed, tenant valid", team: `"Team-A"`, tenant: `"team-a"`, bad: true, differ: true},
		{name: "team malformed only", team: `"Team-A"`, bad: true},
		{name: "team null only", team: `null`, bad: true},
		{name: "tenant empty only", tenant: `""`, bad: true},
		{name: "both malformed", team: `"Team-A"`, tenant: `100`, bad: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var m map[string]any
			b, _ := json.Marshal(signedid.NewClaims("notes", "ann@example.org", "user", "person", now))
			_ = json.Unmarshal(b, &m)
			body, _ := json.Marshal(m)
			extra := ""
			if c.team != "" {
				extra += `,"team":` + c.team
			}
			if c.tenant != "" {
				extra += `,"tenant":` + c.tenant
			}
			body = []byte(strings.TrimSuffix(string(body), "}") + extra + `}`)
			a, err := v.Verify(request("ann@example.org", "user", k.MintRaw(header, body)))
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			got, err := a.Team()
			switch {
			case c.bad && !errors.Is(err, gateway.ErrBadTeam):
				t.Errorf("Team() = %q, %v; want ErrBadTeam", got, err)
			case !c.bad && (err != nil || got != c.want):
				t.Errorf("Team() = %q, %v; want %q", got, err, c.want)
			}
			if c.bad && got != "" {
				t.Errorf("a refused claim returned the team %q", got)
			}
			if differ := errors.Is(err, gateway.ErrTeamClaimsDiffer); differ != c.differ {
				t.Errorf("ErrTeamClaimsDiffer = %v, want %v (%v)", differ, c.differ, err)
			}
		})
	}
}
