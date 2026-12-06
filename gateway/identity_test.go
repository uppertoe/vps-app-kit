package gateway

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestFromRequest(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string][]string
		want    Identity
		err     error
	}{
		{"user", map[string][]string{
			HeaderEmail: {"Ann@EXAMPLE.org"}, HeaderUser: {"ann@example.org"}, HeaderRoles: {"user"},
		}, Identity{Email: "ann@example.org", Name: "ann@example.org", Roles: []string{"user"}}, nil},
		{"several roles, tidied", map[string][]string{HeaderEmail: {"a@x.org"}, HeaderRoles: {" Admin ,user,admin,"}},
			Identity{Email: "a@x.org", Roles: []string{"admin", "user"}}, nil},
		{"network, nobody signed in", map[string][]string{HeaderEmail: {""}, HeaderUser: {""}, HeaderRoles: {"user"}},
			Identity{Roles: []string{"user"}}, nil},
		{"groups are ignored", map[string][]string{HeaderEmail: {"a@x.org"}, HeaderGroups: {"admin"}, HeaderRoles: {"user"}},
			Identity{Email: "a@x.org", Roles: []string{"user"}}, nil},
		{"nothing", map[string][]string{}, Identity{}, ErrNoIdentity},
		{"an older gateway's groups alone", map[string][]string{HeaderEmail: {"a@x.org"}, HeaderGroups: {"admin"}}, Identity{}, ErrNoIdentity},
		{"empty roles", map[string][]string{HeaderEmail: {"a@x.org"}, HeaderRoles: {" , "}}, Identity{}, ErrNoIdentity},
		{"repeated email", map[string][]string{HeaderEmail: {"a@x.org", "b@x.org"}, HeaderRoles: {"user"}}, Identity{}, ErrRepeatedHeader},
		{"repeated roles", map[string][]string{HeaderEmail: {"a@x.org"}, HeaderRoles: {"user", "admin"}}, Identity{}, ErrRepeatedHeader},
		{"not a role name", map[string][]string{HeaderEmail: {"a@x.org"}, HeaderRoles: {"user,a b"}}, Identity{}, ErrBadRole},
		{"two @", map[string][]string{HeaderEmail: {"a@gmail.com@example.org"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"display name", map[string][]string{HeaderEmail: {"Ann <a@x.org>"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"break-glass card", map[string][]string{HeaderEmail: {"breakglass:Front desk cabinet"}, HeaderUser: {"breakglass:Front desk cabinet"}, HeaderRoles: {"user"}},
			Identity{Card: "Front desk cabinet", Roles: []string{"user"}}, nil},
		{"card prefix in capitals", map[string][]string{HeaderEmail: {"BreakGlass:ED"}, HeaderRoles: {"user"}},
			Identity{Card: "ED", Roles: []string{"user"}}, nil},
		{"card with a card role", map[string][]string{HeaderEmail: {"breakglass:ED"}, HeaderRoles: {"emergency"}},
			Identity{Card: "ED", Roles: []string{"emergency"}}, nil},
		{"card with an extra role", map[string][]string{HeaderEmail: {"breakglass:ED"}, HeaderRoles: {"user,admin"}}, Identity{}, ErrBadRole},
		{"card without a label", map[string][]string{HeaderEmail: {"breakglass:"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"card label with a control character", map[string][]string{HeaderEmail: {"breakglass:a\x01b"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"card label with a zero-width joiner", map[string][]string{HeaderEmail: {"breakglass:Room 4\u200dB"}, HeaderRoles: {"user"}},
			Identity{Card: "Room 4\u200dB", Roles: []string{"user"}}, nil},
		{"card label of 200 characters", map[string][]string{HeaderEmail: {"breakglass:" + strings.Repeat("é", 200)}, HeaderRoles: {"user"}},
			Identity{Card: strings.Repeat("é", 200), Roles: []string{"user"}}, nil},
		{"card label of 201 characters", map[string][]string{HeaderEmail: {"breakglass:" + strings.Repeat("é", 201)}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"card label with @", map[string][]string{HeaderEmail: {"breakglass:a@b"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"card label with a comma", map[string][]string{HeaderEmail: {"breakglass:a,b"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"card without roles", map[string][]string{HeaderEmail: {"breakglass:ED"}}, Identity{}, ErrNoIdentity},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			for k, vs := range c.headers {
				for _, v := range vs {
					r.Header.Add(k, v)
				}
			}
			got, err := FromRequest(r)
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if err != nil {
				return
			}
			if got.Email != c.want.Email || got.Name != c.want.Name || got.Card != c.want.Card || !slices.Equal(got.Roles, c.want.Roles) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestHasRole(t *testing.T) {
	admin := Identity{Email: "a@example.org", Roles: []string{"admin"}}
	if !admin.HasRole("admin") || !admin.HasRole("ADMIN") || !admin.HasRole("user") {
		t.Fatal("an admin holds admin, and any role satisfies user")
	}
	if admin.HasRole("editor") || admin.HasRole("") {
		t.Fatal("a role must be held exactly")
	}
	if (Identity{Email: "a@x.org"}).HasRole("user") {
		t.Fatal("no roles satisfies nothing")
	}
	net := Identity{Roles: []string{"user"}}
	if net.Named() || net.Domain() != "" || net.AtDomain("") {
		t.Fatal("a network request names nobody")
	}
	u := Identity{Email: "u@sub.example.org", Roles: []string{"user"}}
	if u.AtDomain("example.org") || !u.AtDomain("sub.example.org") {
		t.Fatal("a domain must match exactly")
	}
}

func TestStripHeaders(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	for _, h := range []string{HeaderUser, HeaderEmail, HeaderRoles, HeaderGroups, "Remote-Name"} {
		r.Header.Set(h, "x")
	}
	StripHeaders(r)
	for _, h := range []string{HeaderUser, HeaderEmail, HeaderRoles, HeaderGroups, "Remote-Name"} {
		if r.Header.Get(h) != "" {
			t.Errorf("%s survived", h)
		}
	}
}

func TestDevBuildAbsent(t *testing.T) {
	if DevEnabled || DevHandler != nil {
		t.Fatal("the default build must not contain the dev stand-in")
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Cookie", "kit_dev_identity=a%40x.org%7Cadmin")
	if _, err := FromRequest(r); !errors.Is(err, ErrNoIdentity) {
		t.Fatal("a dev cookie must mean nothing outside a dev build")
	}
}

func FuzzFromRequest(f *testing.F) {
	f.Add("a@x.org", "user,admin", "")
	f.Add("a@gmail.com@example.org", "admin", "")
	f.Add("", "user", "")
	f.Add("a@x.org", "user", "tenant-a")
	f.Add("a@x.org", "user", "Tenant A")
	f.Fuzz(func(t *testing.T, email, roles, tenant string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(HeaderEmail, email)
		r.Header.Set(HeaderRoles, roles)
		r.Header.Set(HeaderTenant, tenant)
		if tn, err := TenantFrom(r); err == nil && tn != "" && !ValidTenant(tn) {
			t.Fatalf("accepted tenant %q", tn)
		}
		id, err := FromRequest(r)
		if err != nil {
			return
		}
		if len(id.Roles) == 0 {
			t.Fatal("accepted an identity with no role")
		}
		for _, role := range id.Roles {
			if !RoleNameRe.MatchString(role) {
				t.Fatalf("accepted role %q", role)
			}
		}
		if id.Email != "" && id.Domain() == "" {
			t.Fatalf("accepted address %q without a domain", id.Email)
		}
		if id.Tenant != "" {
			t.Fatalf("FromRequest read the tenant %q", id.Tenant)
		}
	})
}

func TestTenantFrom(t *testing.T) {
	req := func(tenants ...string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(HeaderEmail, "a@example.org")
		r.Header.Set(HeaderRoles, "user")
		for _, v := range tenants {
			r.Header.Add(HeaderTenant, v)
		}
		return r
	}
	if tn, err := TenantFrom(req()); err != nil || tn != "" {
		t.Fatalf("no tenant: %q, %v", tn, err)
	}
	if tn, err := TenantFrom(req("ws-7f3a")); err != nil || tn != "ws-7f3a" {
		t.Fatalf("one tenant: %q, %v", tn, err)
	}
	if _, err := TenantFrom(req("a", "b")); err != ErrRepeatedHeader {
		t.Fatalf("two tenants: %v, want ErrRepeatedHeader", err)
	}
	// Anything SQLite could read as a number is refused, so that no column
	// affinity can make two tenants equal.
	for _, bad := range []string{"100", "0100", "1e2", "0x64", "-1", "inf", "infinity", "nan", "Tenant-A", "a b", "a/b", strings.Repeat("a", 65), "-a", "_a"} {
		if _, err := TenantFrom(req(bad)); err != ErrBadTenant {
			t.Errorf("%q: %v, want ErrBadTenant", bad, err)
		}
	}
	// FromRequest never reads the tenant, so an app without tenancy is
	// unaffected by the header, even a malformed or repeated one.
	for _, v := range [][]string{{"ws-7f3a"}, {"100"}, {"a", "b"}} {
		id, err := FromRequest(req(v...))
		if err != nil || id.Tenant != "" {
			t.Fatalf("FromRequest with Remote-Tenant %q: %+v, %v", v, id, err)
		}
	}
	r := req("ws-7f3a")
	StripHeaders(r)
	if r.Header.Get(HeaderTenant) != "" {
		t.Fatal("StripHeaders left Remote-Tenant")
	}
}

func TestTenantKeySeparatesTenants(t *testing.T) {
	key := func(id Identity) string {
		k, err := id.TenantKey("list", "x")
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	a, b, none := key(Identity{Tenant: "a"}), key(Identity{Tenant: "b"}), key(Identity{})
	if a == b || a == none || b == none {
		t.Fatalf("keys collide: %q %q %q", a, b, none)
	}
	// Once the app declares tenancy, an identity with no tenant gets no key,
	// so no two such identities can share a cache entry. The record is set
	// once for the process, so this half runs in a child process.
	if os.Getenv("GATEWAY_TENANCY_CHILD") == "1" {
		RequireTenancy()
		if k, err := (Identity{Email: "a@example.org"}).TenantKey("list"); err != ErrNoTenantKey || k != "" {
			t.Fatalf("no tenant under tenancy: %q, %v; want ErrNoTenantKey", k, err)
		}
		if _, err := (Identity{Tenant: "a"}).TenantKey("list"); err != nil {
			t.Fatalf("a tenant under tenancy: %v", err)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTenantKeySeparatesTenants$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), "GATEWAY_TENANCY_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: TestTenantKeySeparatesTenants") {
		t.Fatalf("with tenancy required: %v\n%s", err, out)
	}
}
