package main

import "testing"

func TestLevelsAndAdmission(t *testing.T) {
	user := &person{email: "u@example.org", role: "user"}
	admin := &person{email: "a@example.org", role: "admin"}
	outsider := &person{email: "o@example.net"}
	anon := &person{}
	cases := []struct {
		level string
		p     *person
		want  bool
	}{
		{"public (landing page)", anon, true},
		{"webhook (github pushes)", anon, true},
		{"role user", anon, false},
		{"role user", outsider, false},
		{"role user", user, true},
		{"role user", admin, true},
		{"role admin", admin, true},
		{"role admin", user, false},
		{"role admin", outsider, false},
	}
	for _, c := range cases {
		if got := c.p.admitted(parseLevel(c.level)); got != c.want {
			t.Errorf("%q admits %s (%q): %v, want %v", c.level, c.p.email, c.p.role, got, c.want)
		}
	}
	for _, s := range []string{"something new", "group fellows", "domain rch.org.au", "signed in", "role a b"} {
		if parseLevel(s).kind != "unknown" {
			t.Errorf("%q must not be guessed", s)
		}
	}
}

func TestConcrete(t *testing.T) {
	for in, want := range map[string]string{"/{$}": "/", "/p/{id}/edit": "/p/x/edit", "/files/{rest...}": "/files/x", "/notes": "/notes"} {
		if got := concrete(in); got != want {
			t.Errorf("concrete(%q) = %q, want %q", in, got, want)
		}
	}
}
