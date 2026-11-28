package gateway

import (
	"errors"
	"net/http/httptest"
	"slices"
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
			HeaderEmail: {"Ann@RCH.org.au"}, HeaderUser: {"ann@rch.org.au"}, HeaderRoles: {"user"},
		}, Identity{Email: "ann@rch.org.au", Name: "ann@rch.org.au", Roles: []string{"user"}}, nil},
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
		{"two @", map[string][]string{HeaderEmail: {"a@gmail.com@rch.org.au"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
		{"display name", map[string][]string{HeaderEmail: {"Ann <a@x.org>"}, HeaderRoles: {"user"}}, Identity{}, ErrBadEmail},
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
			if got.Email != c.want.Email || got.Name != c.want.Name || !slices.Equal(got.Roles, c.want.Roles) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestHasRole(t *testing.T) {
	admin := Identity{Email: "a@rch.org.au", Roles: []string{"admin"}}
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
	u := Identity{Email: "u@sub.rch.org.au", Roles: []string{"user"}}
	if u.AtDomain("rch.org.au") || !u.AtDomain("sub.rch.org.au") {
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
	f.Add("a@x.org", "user,admin")
	f.Add("a@gmail.com@rch.org.au", "admin")
	f.Add("", "user")
	f.Fuzz(func(t *testing.T, email, roles string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(HeaderEmail, email)
		r.Header.Set(HeaderRoles, roles)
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
	})
}
