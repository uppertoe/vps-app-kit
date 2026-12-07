package gateway_test

import (
	"encoding/json"
	"errors"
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
