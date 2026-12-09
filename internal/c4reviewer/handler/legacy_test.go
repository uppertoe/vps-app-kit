//lint:file-ignore SA1019 this file proves that the deprecated names still work

package handler_test

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/teams"
)

// A coordinator written before the rename posts to /_kit/tenant/usage and
// /_kit/tenant/expire with the form field tenant. The handler still answers
// it exactly as it answers the team paths, and every answer names the team
// as both team and tenant.
func TestTheOldPathsAndFieldStillWork(t *testing.T) {
	e := setup(t)
	before := fixture.Rows(t, e.db)
	want, wantTotal := fixture.Expected(before, fixture.Target)

	w := e.do(post(teams.PathUsageTenant, "tenant="+fixture.Target))
	if w.Code != http.StatusOK {
		t.Fatalf("usage: %d %q", w.Code, w.Body.String())
	}
	a := decode(t, w)
	if a.Team != fixture.Target || a.Tenant != fixture.Target || a.Total != wantTotal || !fixture.SameCounts(a.Tables, want) {
		t.Errorf("usage = %+v, want %v total %d", a, want, wantTotal)
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "the usage request")

	w = e.do(post(teams.PathExpireTenant, "tenant="+fixture.Target))
	if w.Code != http.StatusOK {
		t.Fatalf("expire: %d %q", w.Code, w.Body.String())
	}
	fixture.CheckOnlyTeamGone(t, before, fixture.Rows(t, e.db), fixture.Target)
}

// The new path accepts the old field name too, but never both fields, and
// never the old field twice.
func TestOnlyOneOfTheTwoFieldsIsAccepted(t *testing.T) {
	for name, body := range map[string]string{
		"both fields":     "team=" + fixture.Target + "&tenant=" + fixture.Target,
		"the old, twice":  "tenant=" + fixture.Target + "&tenant=" + fixture.Target,
		"the old, empty":  "tenant=",
		"the old, in ids": "tenant=Not-A-Team",
	} {
		e := setup(t)
		before := fixture.Rows(t, e.db)
		w := e.do(post(teams.PathExpire, body))
		if w.Code < 400 || w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			t.Errorf("%s: answered %d, want a 400-class refusal that is not 401 or 403", name, w.Code)
		}
		fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), name)
	}
}

// KIT_TENANT_TOKEN still starts the handler when KIT_TEAM_TOKEN is unset,
// and KIT_TEAM_TOKEN wins when both are set.
func TestTheOldTokenSettingStillStartsTheHandler(t *testing.T) {
	p, _ := fixture.Setup(t)
	t.Setenv(teams.EnvToken, "")
	t.Setenv(teams.EnvTokenTenant, token)
	h, err := teams.FromEnv(p, slog.Default())
	if err != nil || h == nil {
		t.Fatalf("FromEnv with only the old setting: %v, %v", h, err)
	}
	t.Setenv(teams.EnvToken, "short")
	if _, err := teams.FromEnv(p, slog.Default()); err == nil {
		t.Error("FromEnv used the old setting although the new one is set")
	}
}
