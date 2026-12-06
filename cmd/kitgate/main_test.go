package main

import (
	"testing"
	"time"
)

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
		{"role user or network", anon, false},
		{"role user or network", outsider, false},
		{"role user or network", user, true},
		{"role user or network", admin, true},
		{"card role emergency", anon, false},
		{"card role emergency", outsider, false},
		{"card role emergency", user, true},
		{"card role emergency", admin, true},
	}
	for _, c := range cases {
		if got := c.p.admitted(parseLevel(c.level)); got != c.want {
			t.Errorf("%q admits %s (%q): %v, want %v", c.level, c.p.email, c.p.role, got, c.want)
		}
	}
	for _, s := range []string{"something new", "group members", "domain example.org", "signed in", "role a b", "role admin or network", "card role user", "card role a b"} {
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

// The RFC 6238 test vector for SHA-1 at 59 s, cut to six digits.
func TestTOTPCode(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // "12345678901234567890" in base32
	got, err := totpCode(secret, time.Unix(59, 0))
	if err != nil || got != "287082" {
		t.Fatalf("%q %v, want 287082", got, err)
	}
}
