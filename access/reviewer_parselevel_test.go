package access_test

// Reviewer tests for access.ParseLevel, written from DESIGN.md (guard 2)
// without reading the implementation.

import (
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
)

// parseNoPanic calls ParseLevel and turns a panic into a test failure, since
// several constructors panic on input that ParseLevel must refuse instead.
func parseNoPanic(t *testing.T, s string) (l access.Level, err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("ParseLevel(%q) panicked: %v", s, r)
			err = nil
		}
	}()
	return access.ParseLevel(s)
}

// ParseLevel is the inverse of Level.String(), reasons kept.
func TestReviewerParseLevelRoundTrip(t *testing.T) {
	for _, l := range []access.Level{
		access.Public("health check"),
		access.Public("see (the docs) first"),
		access.Webhook("payment events"),
		access.Role("user"),
		access.Role("admin"),
		access.Role("night-shift_2"),
		access.UserOrNetwork(),
		access.CardRole("night"),
	} {
		got, err := parseNoPanic(t, l.String())
		if err != nil {
			t.Errorf("ParseLevel(%q): %v", l.String(), err)
			continue
		}
		if !got.Valid() || !got.Equal(l) || got.String() != l.String() || got.Reason() != l.Reason() {
			t.Errorf("ParseLevel(%q) = %q (reason %q), want %q (reason %q)", l.String(), got.String(), got.Reason(), l.String(), l.Reason())
		}
	}
}

// ParseLevel tells "role user or network" from "role user", and a card role from a role.
func TestReviewerParseLevelDistinct(t *testing.T) {
	l, err := parseNoPanic(t, "role user or network")
	if err != nil || !l.Equal(access.UserOrNetwork()) || l.Equal(access.Role("user")) {
		t.Errorf("role user or network: %q, %v", l.String(), err)
	}
	l, err = parseNoPanic(t, "card role night")
	if err != nil || !l.IsCardRole() || l.Equal(access.Role("night")) {
		t.Errorf("card role night: %q, %v", l.String(), err)
	}
	l, err = parseNoPanic(t, "webhook (payment events)")
	if err != nil || !l.IsWebhook() || l.Equal(access.Public("payment events")) {
		t.Errorf("webhook: %q, %v", l.String(), err)
	}
}

// ParseLevel errors on anything that is not a Level.String() form, without panicking.
func TestReviewerParseLevelRefusesJunk(t *testing.T) {
	for _, s := range []string{
		"",
		"role",
		"role ",
		"role a b",
		"role user or",
		"role user or network extra",
		"public",
		"public ()",
		"public (",
		"public reason",
		"public (has {braces})",
		"public (has \"quotes\")",
		"webhook",
		"webhook ()",
		"superuser",
		"invalid",
		"card role",
		"card role user",
		"card role a b",
		"role Admin!",
	} {
		if l, err := parseNoPanic(t, s); err == nil {
			t.Errorf("ParseLevel(%q) = %q, want an error", s, l.String())
		}
	}
}
