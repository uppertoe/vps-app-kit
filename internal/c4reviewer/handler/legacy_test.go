package handler_test

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/teams"
)

// Canonical routes retain the legacy payload field and duplicate response field.
func TestCanonicalPathsKeepTheLegacyPayload(t *testing.T) {
	e := setup(t)
	before := fixture.Rows(t, e.db)
	want, wantTotal := fixture.Expected(before, fixture.Target)

	w := e.do(post(teams.PathUsage, "tenant="+fixture.Target))
	if w.Code != http.StatusOK {
		t.Fatalf("usage: %d %q", w.Code, w.Body.String())
	}
	a := decode(t, w)
	if a.Team != fixture.Target || a.Tenant != fixture.Target || a.Total != wantTotal || !fixture.SameCounts(a.Tables, want) {
		t.Errorf("usage = %+v, want %v total %d", a, want, wantTotal)
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "the usage request")

	w = e.do(post(teams.PathExpire, "tenant="+fixture.Target))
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

// The removed route names no longer dispatch lifecycle work.
func TestRemovedPathsDoNotChangeData(t *testing.T) {
	e := setup(t)
	before := fixture.Rows(t, e.db)
	for _, path := range []string{"/_kit/tenant/usage", "/_kit/tenant/expire"} {
		w := e.do(post(path, "team="+fixture.Target))
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "removed routes")
}

func TestRemovedTokenSettingIsRefused(t *testing.T) {
	p, _ := fixture.Setup(t)
	for _, canonical := range []string{"", token} {
		t.Setenv(teams.EnvToken, canonical)
		t.Setenv("KIT_TENANT_TOKEN", token)
		h, err := teams.FromEnv(p, slog.Default())
		if h != nil || err == nil || !strings.Contains(err.Error(), "use KIT_TEAM_TOKEN") {
			t.Fatalf("removed setting: %v, %v", h, err)
		}
	}
	t.Setenv("KIT_TENANT_TOKEN", "")
	h, err := teams.FromEnv(p, slog.Default())
	if err != nil || h == nil {
		t.Fatalf("canonical setting: %v, %v", h, err)
	}
}
