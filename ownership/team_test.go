package ownership

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

var (
	ownerA = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Team: "ws-a"}
	peerA  = gateway.Identity{Email: "peer@example.org", Roles: []string{"user"}, Team: "ws-a"}
	adminA = gateway.Identity{Email: "admin@example.org", Roles: []string{"user", "admin"}, Team: "ws-a"}
	adminB = gateway.Identity{Email: "admin-b@example.org", Roles: []string{"user", "admin"}, Team: "ws-b"}
	// The same address in another team is another person's records.
	ownerB = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Team: "ws-b"}
	noTeam = gateway.Identity{Email: "owner@example.org", Roles: []string{"user", "admin"}}
)

func teamsEnv(t *testing.T) {
	t.Helper()
	t.Setenv(SettingTeam, "true")
	t.Setenv(gateway.EnvAssertion, "enforce")
}

func TestPersonIsTakenFromTheVerifiedValue(t *testing.T) {
	boss := gateway.Identity{Email: "boss@example.org", Roles: []string{"user", "admin"}, Team: "ws-a"}
	ctx := verified.MarkPerson(verified.Mark(context.Background(), "ws-a"), "ann@example.org", "", []string{"user"})
	got := identity(gateway.WithIdentity(ctx, boss))
	if got.Email != "ann@example.org" || strings.Join(got.Roles, ",") != "user" {
		t.Fatalf("a swapped identity acted as %q with %v", got.Email, got.Roles)
	}
	got = identity(gateway.WithIdentity(verified.Mark(context.Background(), "ws-a"), boss))
	if got.Email != "" || len(got.Roles) != 0 {
		t.Fatalf("an identity nobody verified acted as %q with %v", got.Email, got.Roles)
	}
}

func TestNoTeamsRefusedOnATeamGateway(t *testing.T) {
	db, p := func() (*sql.DB, *manifest.Manifest) {
		db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if _, err := db.Exec(schema); err != nil {
			t.Fatal(err)
		}
		m, err := manifest.Parse([]byte(testManifest))
		if err != nil {
			t.Fatal(err)
		}
		return db, m
	}()
	ctx := context.Background()

	// The canonical setting says the gateway signs team claims.
	for _, names := range [][]string{{gateway.EnvSendsTeam}} {
		t.Setenv(gateway.EnvSendsTeam, "")
		t.Setenv("GATEWAY_SENDS_TENANT", "")
		for _, n := range names {
			t.Setenv(n, "true")
		}
		_, err := New(ctx, db, p)
		if !errors.Is(err, ErrTeamsUndeclared) {
			t.Fatalf("%v set: %v, want ErrTeamsUndeclared", names, err)
		}
		for _, want := range []string{"teams:", "NewWithStore", gateway.EnvSendsTeam} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the message %q does not name %q", err, want)
			}
		}
	}
	t.Setenv(gateway.EnvSendsTeam, "")
	t.Setenv("GATEWAY_SENDS_TENANT", "")

	for _, value := range []string{"true", "false", "1"} {
		t.Setenv("GATEWAY_SENDS_TENANT", value)
		if _, err := New(ctx, db, p); err == nil || !strings.Contains(err.Error(), "removed in v0.30.0") || !strings.Contains(err.Error(), gateway.EnvSendsTeam) {
			t.Fatalf("legacy setting %q: %v", value, err)
		}
	}
	t.Setenv("GATEWAY_SENDS_TENANT", "")

	// A server that sends no team claim leaves the app as it was, whether
	// the setting is unset, empty or anything but exactly "true".
	for _, v := range []string{"", "false", "1", "TRUE"} {
		t.Setenv(gateway.EnvSendsTeam, v)
		if _, err := New(ctx, db, p); err != nil {
			t.Errorf("%s=%q: %v, want the app to start", SettingTeam, v, err)
		}
	}
}

func TestOwnershipRefusesTeamFiles(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nteams:\n  label: Team\nrecords:\n  - table: requests\n    label: Requests\n    owner: author_email\n    read: private\n    change: private\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "NewWithStore") {
		t.Fatalf("New: %v, want a refusal that names NewWithStore", err)
	}
}
