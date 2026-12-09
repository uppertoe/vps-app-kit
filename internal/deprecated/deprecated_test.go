//lint:file-ignore SA1019 this file proves that the deprecated names still work

// Package deprecated_test proves that each name from before tenant was
// renamed team still works for one version, as the same value as its
// replacement. The whole file goes with the aliases in v0.30.0.
package deprecated_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/mail"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/seed"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teams"
	"github.com/uppertoe/vps-app-kit/tenancy"
	"github.com/uppertoe/vps-app-kit/testkit"
)

func TestTheOldGatewayNamesAreTheNewOnes(t *testing.T) {
	if !gateway.ValidTenant("team-a") || gateway.ValidTenant("Team-A") || gateway.ValidTenant("inf") {
		t.Error("ValidTenant differs from ValidTeam")
	}
	if gateway.TenantRe != gateway.TeamRe || !errors.Is(gateway.ErrBadTenant, gateway.ErrBadTeam) || gateway.ErrNoTenantKey != gateway.ErrNoTeamKey {
		t.Error("an old variable is not its replacement")
	}
	gateway.RequireTenancy()
	if !gateway.TeamsRequired() || !gateway.TenancyRequired() {
		t.Error("RequireTenancy did not require teams")
	}
	id := gateway.Identity{Team: "team-a"}
	k1, e1 := id.TenantKey("x")
	k2, e2 := id.TeamKey("x")
	if k1 != k2 || e1 != nil || e2 != nil {
		t.Errorf("TenantKey %q, %v differs from TeamKey %q, %v", k1, e1, k2, e2)
	}
	if _, err := (gateway.Identity{}).TenantKey("x"); !errors.Is(err, gateway.ErrNoTenantKey) {
		t.Errorf("TenantKey with no team: %v", err)
	}
}

// An identity built with the old field still names its team. One that sets
// both fields to different values names none.
func TestIdentityTenantFieldFollowsTeam(t *testing.T) {
	for name, c := range map[string]struct {
		in   gateway.Identity
		want string
	}{
		"old only":    {gateway.Identity{Tenant: "team-a"}, "team-a"},
		"new only":    {gateway.Identity{Team: "team-a"}, "team-a"},
		"both agree":  {gateway.Identity{Team: "team-a", Tenant: "team-a"}, "team-a"},
		"both differ": {gateway.Identity{Team: "team-a", Tenant: "team-b"}, ""},
		"neither":     {gateway.Identity{}, ""},
	} {
		got, ok := gateway.From(gateway.WithIdentity(context.Background(), c.in))
		if !ok || got.Team != c.want || got.Tenant != c.want {
			t.Errorf("%s: Team %q, Tenant %q, want %q for both", name, got.Team, got.Tenant, c.want)
		}
		if k, err := c.in.TeamKey(); (err == nil) != (c.want != "") || (err == nil && k == "") {
			t.Errorf("%s: TeamKey %q, %v", name, k, err)
		}
	}
}

func TestTheOldOwnershipJobsMailAndPackageNamesAreTheNewOnes(t *testing.T) {
	if ownership.SettingTenant != ownership.SettingTeam || ownership.SettingTeam != "GATEWAY_SENDS_TENANT" {
		t.Error("SettingTenant differs from SettingTeam, which names the server's setting")
	}
	if ownership.ErrNoTenant != ownership.ErrNoTeam || ownership.ErrNotTenanted != ownership.ErrNotTeamScoped {
		t.Error("an old error is not its replacement")
	}
	var p *ownership.Policy
	if p.Tenanted() != p.TeamScoped() {
		t.Error("Tenanted differs from TeamScoped")
	}
	if mail.HeaderTenant != mail.HeaderTeam {
		t.Error("mail.HeaderTenant differs from HeaderTeam")
	}
	if tenancy.PathUsage != teams.PathUsageTenant || tenancy.PathExpire != teams.PathExpireTenant || tenancy.EnvToken != teams.EnvTokenTenant || tenancy.MinToken != teams.MinToken {
		t.Error("package tenancy differs from package teams")
	}
	var _ tenancy.Options = teams.Options{}
	_ = jobs.CancelTenant
}

func TestTheOldSeedAndTestkitNamesAreTheNewOnes(t *testing.T) {
	p := seed.DefaultPlan(10)
	p.Teams, p.Tenants = 1, 3
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if n := p.Team(i); n < 1 || n > 3 || n != p.Tenant(i) {
			t.Fatalf("record %d: Team %d, Tenant %d", i, p.Team(i), p.Tenant(i))
		}
	}
	if testkit.TenantA != testkit.TeamA || testkit.TenantB != testkit.TeamB {
		t.Error("TenantA or TenantB differs from its replacement")
	}
	if g := (testkit.Identity{Email: "a@example.org", Tenant: testkit.TeamA}).Gateway(); g.Team != testkit.TeamA {
		t.Errorf("testkit.Identity.Tenant is not read: %+v", g)
	}
	if g := (testkit.Identity{Email: "a@example.org", Team: testkit.TeamA, Tenant: testkit.TeamB}).Gateway(); g.Team != "" {
		t.Errorf("an identity with two different teams names %q", g.Team)
	}
}

const head = "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n"

// The old tenancy and tenant keys are read as teams and team, set under both
// names, and listed in Deprecated; naming a key under both names is refused.
func TestTheOldManifestKeysAreRead(t *testing.T) {
	m, err := manifest.Parse([]byte(head + "tenancy: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, tenant: w, read: private, change: private}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !m.TeamScoped() || !m.Tenanted() || m.Teams == nil || m.Tenancy != m.Teams || m.Records[0].Team != "w" || m.Records[0].Tenant != "w" {
		t.Errorf("the old keys were not read: %+v", m)
	}
	if len(m.Deprecated) != 2 {
		t.Errorf("Deprecated = %v, want tenancy and tenant", m.Deprecated)
	}
	var _ manifest.Tenancy = *m.Tenancy
	clean, err := manifest.Parse([]byte(head + "teams: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, team: w, read: private, change: private}\n"))
	if err != nil || len(clean.Deprecated) != 0 {
		t.Errorf("the new keys: %v, Deprecated %v", err, clean.Deprecated)
	}
	for name, src := range map[string]string{
		"both sections": head + "teams: {label: Team}\ntenancy: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, team: w, read: private, change: private}\n",
		"both keys":     head + "teams: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, team: w, tenant: w, read: private, change: private}\n",
	} {
		if _, err := manifest.Parse([]byte(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A manifest built in Go with the old fields is team-scoped, so ownership.New
// asks for the server's team setting and never accepts it as a manifest
// without teams.
func TestAManifestBuiltWithTheOldFieldsIsTeamScoped(t *testing.T) {
	m := &manifest.Manifest{
		Name: "demo", Tenancy: &manifest.Tenancy{Label: "Team"},
		Records: []manifest.Record{{Table: "requests", Label: "Requests", Owner: "author_email", Tenant: "team", Read: "private", Change: "private"}},
	}
	if !m.TeamScoped() || !m.Tenanted() {
		t.Fatal("a manifest with Tenancy is not team-scoped")
	}
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t.Setenv(ownership.SettingTeam, "")
	if _, err := ownership.New(context.Background(), db, m); err == nil {
		t.Fatal("ownership.New accepted a team-scoped manifest without the server's team setting")
	}
	if m.Teams == nil || m.Records[0].Team != "team" {
		t.Errorf("New did not move the old fields: %+v", m)
	}
	m.Records[0].Tenant = "other"
	if err := m.Resolve(); err == nil {
		t.Error("Resolve accepted Team and Tenant that differ")
	}
}
