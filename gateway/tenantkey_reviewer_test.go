// target: gateway (package gateway_test)
//
// Reviewer tests for C1: cache keys built with TenantKey never collide
// across tenants, never come from an identity with no tenant, and the dev
// stand-in cannot supply a tenant in a production build.
package gateway_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

var rvTenants = []string{"a", "b", "ab", "a-b", "a_b", "a-", "a_", "b-c", "aa", "a0", strings.Repeat("z", 64)}

var rvParts = [][]string{
	nil,
	{""},
	{"", ""},
	{"b"},
	{"b:c"},
	{"b", "c"},
	{":b"},
	{"-b"},
	{"_b"},
	{"\x00"},
	{"b\x00c"},
	{"|"},
	{"/"},
	{"\x1f"},
	{"\n"},
	{"%3A"},
	{"a:b"},
	{"a", "b"},
	{"b-c"},
}

// Every pair (tenant, parts) with distinct tenants gives distinct keys,
// including the cases the design names: tenant "a" with part "b:c" against
// a tenant "a:b" with part "c" (impossible as a tenant, so it must not be
// constructible), and tenant "a" with "-b" against tenant "a-" with "b".
func TestTenantKeysOfDifferentTenantsNeverCollide(t *testing.T) {
	owner := map[string]string{}
	for _, tn := range rvTenants {
		id := gateway.Identity{Email: "x@example.org", Roles: []string{"user"}, Tenant: tn}
		for _, parts := range rvParts {
			k, err := id.TenantKey(parts...)
			if err != nil {
				t.Fatalf("TenantKey(%q, %q): %v", tn, parts, err)
			}
			if prev, ok := owner[k]; ok && prev != tn {
				t.Errorf("tenant %q and tenant %q share the key %q", prev, tn, k)
			}
			owner[k] = tn
		}
	}
}

// A cache that clears one tenant's entries by prefix must not clear
// another's: no key of one tenant starts with the bare key of another.
func TestTenantKeyPrefixIsUnambiguous(t *testing.T) {
	for _, t1 := range rvTenants {
		base, err := gateway.Identity{Tenant: t1}.TenantKey()
		if err != nil {
			t.Fatal(err)
		}
		for _, t2 := range rvTenants {
			if t1 == t2 {
				continue
			}
			for _, parts := range rvParts {
				k, _ := gateway.Identity{Tenant: t2}.TenantKey(parts...)
				if strings.HasPrefix(k, base) {
					t.Errorf("tenant %q's key %q starts with tenant %q's prefix %q", t2, k, t1, base)
				}
			}
		}
	}
}

// Within one tenant, two different part lists should give two different
// keys, or a cache keyed (record, field) could serve one record's entry for
// another. The design note does not promise this; see FINDINGS.md.
func TestTenantKeyPartsAreUnambiguousWithinATenant(t *testing.T) {
	id := gateway.Identity{Tenant: "alpha"}
	seen := map[string]string{}
	for _, parts := range rvParts {
		k, _ := id.TenantKey(parts...)
		desc := strings.Join(parts, "‖") + "#" + string(rune('0'+len(parts)))
		if prev, ok := seen[k]; ok && prev != desc {
			t.Errorf("parts %q and %q share the key %q", prev, desc, k)
		}
		seen[k] = desc
	}
}

func TestTenantKeyRefusesNoTenant(t *testing.T) {
	for _, id := range []gateway.Identity{
		{},
		{Email: "x@example.org", Roles: []string{"user"}},
		{Card: "Test card", Roles: []string{"user"}},
	} {
		if k, err := id.TenantKey("x"); err == nil {
			t.Errorf("%+v gave the key %q", id, k)
		}
	}
}

// An identity built in code with a tenant the claim could never carry is
// refused rather than keyed, so a key cannot be forged to look like
// another tenant's (for example tenant "a:b" against tenant "a" with part
// "b").
func TestTenantKeyRefusesInvalidTenants(t *testing.T) {
	for _, tn := range []string{"A", "a:b", "a|b", "a/b", "a\x00", "1a", "-a", " a", "a ", strings.Repeat("a", 65), "аlpha"} {
		if k, err := (gateway.Identity{Tenant: tn}).TenantKey("c"); err == nil {
			t.Errorf("tenant %q gave the key %q", tn, k)
		}
	}
	a, _ := gateway.Identity{Tenant: "a"}.TenantKey("b:c")
	if k, err := (gateway.Identity{Tenant: "a:b"}).TenantKey("c"); err == nil && k == a {
		t.Errorf("tenant a:b forged tenant a's key %q", k)
	}
}

// The header is never a source of the tenant: FromRequest ignores it, and
// StripHeaders deletes every copy.
func TestRemoteTenantHeaderIsNeverRead(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set(gateway.HeaderEmail, "x@example.org")
	r.Header.Set(gateway.HeaderUser, "x@example.org")
	r.Header.Set(gateway.HeaderRoles, "user")
	r.Header.Add(gateway.HeaderTenant, "alpha")
	r.Header.Add(gateway.HeaderTenant, "beta")
	id, err := gateway.FromRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if id.Tenant != "" {
		t.Errorf("FromRequest took the tenant %q from a header", id.Tenant)
	}
	gateway.StripHeaders(r)
	if v := r.Header.Values(gateway.HeaderTenant); len(v) != 0 {
		t.Errorf("StripHeaders left %q", v)
	}
	// Header names are case-insensitive on the wire; Go canonicalises them,
	// but a raw map entry under another spelling must not survive either.
	r.Header["remote-tenant"] = []string{"beta"}
	r.Header["REMOTE-TENANT"] = []string{"beta"}
	gateway.StripHeaders(r)
	for k := range r.Header {
		if strings.EqualFold(k, gateway.HeaderTenant) {
			t.Errorf("StripHeaders left the header under the key %q", k)
		}
	}
}

// In a production build (no "dev" tag) the dev stand-in cannot set a
// tenant, whatever the environment says.
func TestDevStandInCannotSetATenantInProduction(t *testing.T) {
	if gateway.DevEnabled {
		t.Skip("dev build")
	}
	t.Setenv("DEV_IDENTITY_EMAIL", "x@example.org")
	t.Setenv("DEV_IDENTITY_ROLES", "user,admin")
	t.Setenv("DEV_IDENTITY_TENANT", "alpha")
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "kit_dev_identity", Value: "x@example.org|user|alpha"})
	id, err := gateway.FromRequest(r)
	if err == nil || id.Tenant != "" {
		t.Errorf("a production build read a dev identity: %+v %v", id, err)
	}
}
