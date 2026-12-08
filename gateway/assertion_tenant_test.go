package gateway_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// The tenant travels only as the assertion's tenant claim. An absent claim
// means no tenant; a present one must be a tenant identifier, and anything
// else, null and "" included, answers ErrBadTenant rather than no tenant.
func TestAssertionTenantClaim(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	header := `{"alg":"EdDSA","typ":"JWT","kid":"` + k.KID + `"}`
	withTenant := func(raw string) string {
		var m map[string]any
		b, _ := json.Marshal(signedid.NewClaims("notes", "ann@example.org", "user", "person", now))
		_ = json.Unmarshal(b, &m)
		body, _ := json.Marshal(m)
		if raw != "" {
			body = []byte(strings.TrimSuffix(string(body), "}") + `,"tenant":` + raw + `}`)
		}
		return k.MintRaw(header, body)
	}
	for _, c := range []struct {
		raw, want string
		bad       bool
	}{
		{raw: "", want: ""},
		{raw: `"w0123456789abcdefghijklmnop"`, want: "w0123456789abcdefghijklmnop"},
		{raw: `"tenant-a"`, want: "tenant-a"},
		{raw: `null`, bad: true},
		{raw: `""`, bad: true},
		{raw: `100`, bad: true},
		{raw: `["tenant-a"]`, bad: true},
		{raw: `{"id":"tenant-a"}`, bad: true},
		{raw: `"0100"`, bad: true},
		{raw: `"1e2"`, bad: true},
		{raw: `"Tenant-A"`, bad: true},
		{raw: `"inf"`, bad: true},
		{raw: `"` + "t" + strings.Repeat("a", 64) + `"`, bad: true},
		{raw: `"tenant-a\u001fx"`, bad: true},
		{raw: `"tenant-a\u0000"`, bad: true},
		{raw: `"tenant‐a"`, bad: true},
		{raw: `"{http.reverse_proxy.header.Remote-Tenant}"`, bad: true},
	} {
		r := request("ann@example.org", "user", withTenant(c.raw))
		a, err := v.Verify(r)
		if err != nil {
			t.Fatalf("%s: Verify: %v", c.raw, err)
		}
		got, err := a.Tenant()
		switch {
		case c.bad && !errors.Is(err, gateway.ErrBadTenant):
			t.Errorf("%s: Tenant() = %q, %v; want ErrBadTenant", c.raw, got, err)
		case !c.bad && (err != nil || got != c.want):
			t.Errorf("%s: Tenant() = %q, %v; want %q", c.raw, got, err, c.want)
		}
	}
}

// A verified tenant claim with no Remote-Tenant header is the normal case,
// never a mismatch, and a Remote-Tenant header is never compared with the
// claim: the router deletes it.
func TestAssertionTenantNeedsNoHeader(t *testing.T) {
	k := signedid.Generate()
	v := verifier(t, gateway.AssertionEnforce, k)
	c := signedid.NewClaims("notes", "ann@example.org", "user", "person", now)
	c.Tenant = "tenant-a"
	for _, hdr := range []string{"", "tenant-b", "{http.reverse_proxy.header.Remote-Tenant}"} {
		r := request("ann@example.org", "user", k.Mint(c))
		if hdr != "" {
			r.Header.Set(gateway.HeaderTenant, hdr)
		}
		a, err := v.Verify(r)
		if err != nil {
			t.Fatalf("header %q: %v", hdr, err)
		}
		if got, err := a.Tenant(); err != nil || got != "tenant-a" {
			t.Fatalf("header %q: Tenant() = %q, %v", hdr, got, err)
		}
	}
}

// The team claim is read first and the tenant claim is the fallback while
// Interlock signs both. Both present and equal is the normal transition
// case; both present and different leaves the person in no team, with a
// warning naming both values.
func TestAssertionTeamClaim(t *testing.T) {
	k := signedid.Generate()
	header := `{"alg":"EdDSA","typ":"JWT","kid":"` + k.KID + `"}`
	for _, c := range []struct {
		name, team, tenant, want string
		bad, warn                bool
	}{
		{name: "neither"},
		{name: "team only", team: `"team-a"`, want: "team-a"},
		{name: "tenant only", tenant: `"tenant-a"`, want: "tenant-a"},
		{name: "both equal", team: `"team-a"`, tenant: `"team-a"`, want: "team-a"},
		{name: "both different", team: `"team-a"`, tenant: `"team-b"`, warn: true},
		{name: "team valid, tenant malformed", team: `"team-a"`, tenant: `"Team-A"`, warn: true},
		{name: "team malformed, tenant valid", team: `"Team-A"`, tenant: `"team-a"`, warn: true},
		{name: "team malformed only", team: `"Team-A"`, bad: true},
		{name: "team null only", team: `null`, bad: true},
		{name: "tenant malformed only", tenant: `""`, bad: true},
		{name: "both malformed", team: `"Team-A"`, tenant: `100`, bad: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logs bytes.Buffer
			set := gateway.KeySet{k.KID: k.Public()}
			v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "notes", Keys: set, Now: clock,
				Log: slog.New(slog.NewTextHandler(&logs, nil))})
			if err != nil {
				t.Fatal(err)
			}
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
			got, err := a.Tenant()
			switch {
			case c.bad && !errors.Is(err, gateway.ErrBadTenant):
				t.Errorf("Tenant() = %q, %v; want ErrBadTenant", got, err)
			case !c.bad && (err != nil || got != c.want):
				t.Errorf("Tenant() = %q, %v; want %q", got, err, c.want)
			}
			warned := strings.Contains(logs.String(), "differ")
			if warned != c.warn {
				t.Errorf("warned = %v, want %v; log: %s", warned, c.warn, logs.String())
			}
			if c.warn && !(strings.Contains(logs.String(), "team="+"\"") || strings.Contains(logs.String(), "team=")) {
				t.Errorf("warning does not name the team value: %s", logs.String())
			}
		})
	}
}
