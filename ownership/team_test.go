//lint:file-ignore SA1019 the old name of the setting is read, and tested, until v0.30.0

package ownership

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

const teamManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
teams:
  label: Team
records:
  - table: requests
    label: Requests
    owner: author_email
    team: team
    read: managed:admin
    change: managed:admin
  - table: resources
    label: Resources
    team: team
    baseline: true
    read: public
    change: role:admin
    reason: Everyone in a team sees the resources they may book
`

const teamSchema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT, body TEXT NOT NULL);
CREATE TABLE resources (id INTEGER PRIMARY KEY, team TEXT, body TEXT NOT NULL);
`

var (
	ownerA = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Team: "ws-a"}
	peerA  = gateway.Identity{Email: "peer@example.org", Roles: []string{"user"}, Team: "ws-a"}
	adminA = gateway.Identity{Email: "admin@example.org", Roles: []string{"user", "admin"}, Team: "ws-a"}
	adminB = gateway.Identity{Email: "admin-b@example.org", Roles: []string{"user", "admin"}, Team: "ws-b"}
	// The same address in another team is another person's records.
	ownerB = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Team: "ws-b"}
	noTeam = gateway.Identity{Email: "owner@example.org", Roles: []string{"user", "admin"}}
)

// Requests 1 and 2 are the owner's and the peer's in ws-a, 3 the owner's
// address in ws-b. Resource 1 is the baseline, 2 belongs to ws-a and 3 to
// ws-b.
// teamsEnv sets the two settings an app that declares teams needs.
func teamsEnv(t *testing.T) {
	t.Helper()
	t.Setenv(SettingTeam, "true")
	t.Setenv(gateway.EnvAssertion, "enforce")
}

func teamSetup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	teamsEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(teamSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO requests(author_email, team, body) VALUES
		('owner@example.org', 'ws-a', 'r1'), ('peer@example.org', 'ws-a', 'r2'), ('owner@example.org', 'ws-b', 'r3');
		INSERT INTO resources(team, body) VALUES (NULL, 'baseline'), ('ws-a', 'a'), ('ws-b', 'b');`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(teamManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func TestTeamCheck(t *testing.T) {
	p, _ := teamSetup(t)
	for _, c := range []struct {
		name  string
		ctx   context.Context
		table string
		id    any
		a     Action
		ok    bool
	}{
		{"owner reads own request", as(ownerA), "requests", 1, Read, true},
		{"owner reads peer's request", as(ownerA), "requests", 2, Read, false},
		{"admin reads peer's request in the same team", as(adminA), "requests", 2, Read, true},
		{"admin edits peer's request in the same team", as(adminA), "requests", 2, Edit, true},
		{"admin of another team reads the request", as(adminB), "requests", 1, Read, false},
		{"admin of another team edits the request", as(adminB), "requests", 1, Edit, false},
		{"the same address in another team", as(ownerB), "requests", 1, Read, false},
		{"the same address reaches its own team's record", as(ownerB), "requests", 3, Read, true},
		{"a person with no team", as(noTeam), "requests", 1, Read, false},
		{"anonymous", context.Background(), "requests", 1, Read, false},
		{"everyone reads the baseline", as(ownerA), "resources", 1, Read, true},
		{"anonymous reads the baseline", context.Background(), "resources", 1, Read, true},
		{"anonymous reads a team's resource", context.Background(), "resources", 2, Read, false},
		{"nobody edits the baseline, not even an admin", as(adminA), "resources", 1, Edit, false},
		{"admin edits own team's resource", as(adminA), "resources", 2, Edit, true},
		{"admin edits another team's resource", as(adminA), "resources", 3, Edit, false},
		{"a member reads another team's public resource", as(ownerA), "resources", 3, Read, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := p.Check(c.ctx, c.table, c.id, c.a)
			switch {
			case c.ok && err != nil:
				t.Fatalf("refused: %v", err)
			case !c.ok && !errors.Is(err, ErrNotFound):
				t.Fatalf("got %v, want ErrNotFound", err)
			}
		})
	}
}

// gateway.WithIdentity is public, so an app can build an identity naming any
// team. Only the team the kit verified counts: an identity that names a
// team nobody verified names no team, and reaches no team's row, nor does
// one that names a different team from the one verified. (The independent
// review of the verified-team change forged team B this way.)
func TestTeamIgnoresAnIdentityNobodyVerified(t *testing.T) {
	p, db := teamSetup(t)
	forged := adminB
	swapped := gateway.WithIdentity(verified.Mark(context.Background(), "ws-a"), adminB)
	for name, ctx := range map[string]context.Context{
		"an identity nobody verified":         gateway.WithIdentity(context.Background(), forged),
		"identity swapped after verification": swapped,
		"verified absence, identity naming":   gateway.WithIdentity(verified.Mark(context.Background(), ""), forged),
	} {
		if _, err := p.Check(ctx, "requests", 3, Read); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: Check reached team B's record: %v", name, err)
		}
		if got := listed(t, p, db, ctx, "requests"); got != "" {
			t.Fatalf("%s: Visible listed %q", name, got)
		}
	}
	// A verified team is still honoured, as the router and the queue attach it.
	if _, err := p.Check(as(adminB), "requests", 3, Read); err != nil {
		t.Fatalf("the verified team B: %v", err)
	}
}

func listed(t *testing.T, p *Policy, db *sql.DB, ctx context.Context, table string) string {
	t.Helper()
	sc, err := p.Visible(ctx, table)
	if err != nil {
		t.Fatal(err)
	}
	cond, args, err := sc.Where(table)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT body FROM `+table+` WHERE `+cond+` ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b string
		_ = rows.Scan(&b)
		out = append(out, b)
	}
	return strings.Join(out, ",")
}

func TestTeamVisible(t *testing.T) {
	p, db := teamSetup(t)
	for _, c := range []struct {
		name, table, want string
		ctx               context.Context
	}{
		{"admin lists own team", "requests", "r1,r2", as(adminA)},
		{"admin of another team sees only that team", "requests", "r3", as(adminB)},
		{"owner lists own", "requests", "r1", as(ownerA)},
		{"same address in another team", "requests", "r3", as(ownerB)},
		{"no team", "requests", "", as(noTeam)},
		{"baseline and own team", "resources", "baseline,a", as(ownerA)},
		{"baseline and the other team", "resources", "baseline,b", as(adminB)},
		{"anonymous sees the baseline only", "resources", "baseline", context.Background()},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := listed(t, p, db, c.ctx, c.table); got != c.want {
				t.Fatalf("listed %q, want %q", got, c.want)
			}
		})
	}
}

func TestTeamCreate(t *testing.T) {
	p, _ := teamSetup(t)
	g, err := p.Create(as(ownerA), "requests")
	if err != nil {
		t.Fatal(err)
	}
	if tn, err := g.Team("requests"); err != nil || tn != "ws-a" {
		t.Fatalf("Team = %q, %v; want ws-a", tn, err)
	}
	if _, err := g.Team("resources"); !errors.Is(err, ErrNoGrant) {
		t.Fatalf("a grant for another table: %v, want ErrNoGrant", err)
	}
	if _, err := p.Create(as(noTeam), "requests"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a person with no team created a record: %v", err)
	}
	resetRegistry(t)
	every := Unrestricted("requests", "The test of a record added without a team")
	g2 := every.CreateFor("owner@example.org")
	// The grant allows nothing, so a store cannot insert a record with no
	// team from it.
	if _, err := g2.Owner("requests"); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("Owner on CreateFor's grant: %v, want ErrNoTeam", err)
	}
	if _, err := g2.Team("requests"); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("Team on CreateFor's grant: %v, want ErrNoTeam", err)
	}
	for _, bad := range []string{"", "0100", "Team-A", "a b"} {
		if _, err := every.CreateForTeam("owner@example.org", bad).Team("requests"); !errors.Is(err, ErrNoTeam) {
			t.Fatalf("CreateForTeam(%q): %v, want ErrNoTeam", bad, err)
		}
	}
	g3 := every.CreateForTeam("owner@example.org", "ws-b")
	if tn, err := g3.Team("requests"); err != nil || tn != "ws-b" {
		t.Fatalf("CreateForTeam: %q, %v", tn, err)
	}
	// A grant made outside the package with a team the gateway would
	// never name is refused by Team, whatever made it.
	if _, err := (Grant{table: "requests", action: create, owner: "a@example.org", team: "100"}).Team("requests"); !errors.Is(err, ErrNoTeam) {
		t.Fatalf("a grant with a numeric team: %v, want ErrNoTeam", err)
	}
}

// The record moves to another team between the check and the write; a
// write built with Where must not touch it.
func TestTeamWhereRefusesARecordThatMoved(t *testing.T) {
	p, db := teamSetup(t)
	g, err := p.Check(as(adminA), "requests", 2, Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE requests SET team = 'ws-b' WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	cond, args, err := g.Where("requests", Edit)
	if err != nil {
		t.Fatal(err)
	}
	if err := Changed(db.Exec(`UPDATE requests SET body = 'changed' WHERE `+cond, args...)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

// A read flag shares a record within its team, never across teams.
func TestTeamReadFlagStaysInTeam(t *testing.T) {
	teamsEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE recipes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT, shared INTEGER, body TEXT);
		INSERT INTO recipes(author_email, team, shared, body) VALUES ('owner@example.org', 'ws-a', 1, 'x');`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(`name: demo
title: Demo
subdomain: demo
data_class: personal
teams: {label: Team}
records:
  - {table: recipes, label: Recipes, owner: author_email, team: team, read: private, change: private, read_flag: shared, reason: Authors share recipes}
`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(as(peerA), "recipes", 1, Read); err != nil {
		t.Fatalf("a shared recipe in the same team was refused: %v", err)
	}
	if _, err := p.Check(as(adminB), "recipes", 1, Read); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a shared recipe reached another team: %v", err)
	}
}

func TestTeamsManifest(t *testing.T) {
	head := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n"
	for name, c := range map[string]struct{ yaml, want string }{
		"teams without a team column": {head + "teams: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, read: private, change: private}\n", "must name the column that holds its team"},
		"a team column without teams": {head + "records:\n  - {table: a, label: A, owner: o, team: w, read: private, change: private}\n", "declares no teams"},
		"baseline without teams":      {head + "records:\n  - {table: a, label: A, owner: o, baseline: true, read: private, change: private}\n", "baseline needs teams"},
		"the team is the owner":       {head + "teams: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, team: o, read: private, change: private}\n", "its own column"},
		"teams without a label":       {head + "teams: {label: \"\"}\nrecords:\n  - {table: a, label: A, owner: o, team: w, read: private, change: private}\n", "teams.label"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := manifest.Parse([]byte(c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
}

func TestTeamNewChecksTheColumn(t *testing.T) {
	teamsEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT, body TEXT); CREATE TABLE resources (id INTEGER PRIMARY KEY, team TEXT, body TEXT);`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(teamManifest))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "requests.team") {
		t.Fatalf("got %v, want the missing team column named", err)
	}
}

// With numeric affinity SQLite stores "100", "0100" and "1e2" as the same
// value, so three teams would share their records. New refuses a team
// column without TEXT affinity.
func TestTeamColumnNeedsTextAffinity(t *testing.T) {
	teamsEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// The probe: the collision is real.
	if _, err := db.Exec(`CREATE TABLE probe (w NUMERIC); INSERT INTO probe VALUES ('100'), ('0100'), ('1e2')`); err != nil {
		t.Fatal(err)
	}
	var distinct int
	if err := db.QueryRow(`SELECT count(DISTINCT w) FROM probe`).Scan(&distinct); err != nil || distinct != 1 {
		t.Fatalf("the probe found %d distinct values (%v); the test no longer shows the collision", distinct, err)
	}
	m, err := manifest.Parse([]byte(`name: demo
title: Demo
subdomain: demo
data_class: personal
teams: {label: Team}
records:
  - {table: items, label: Items, owner: author_email, team: team, read: private, change: private}
`))
	if err != nil {
		t.Fatal(err)
	}
	for typ, ok := range map[string]bool{
		"TEXT": true, "VARCHAR(64)": true, "CHARACTER(20)": true, "CLOB": true, "text": true,
		"INTEGER": false, "NUMERIC": false, "": false, "REAL": false, "BLOB": false, "BIGINT": false,
		"POINT": false, "TINT": false, "CHARINT": false,
	} {
		t.Run(typ, func(t *testing.T) {
			if _, err := db.Exec(`DROP TABLE IF EXISTS items; CREATE TABLE items (id INTEGER PRIMARY KEY, author_email TEXT, team ` + typ + `, body TEXT)`); err != nil {
				t.Fatal(err)
			}
			_, err := New(context.Background(), db, m)
			switch {
			case ok && err != nil:
				t.Fatalf("a %q column was refused: %v", typ, err)
			case !ok && (err == nil || !strings.Contains(err.Error(), "must be declared TEXT")):
				t.Fatalf("a %q column: %v, want a refusal", typ, err)
			}
		})
	}
}

// The condition is one parenthesised expression, so a statement that
// negates or combines it cannot separate the team clause from the rest.
func TestTeamConditionIsParenthesised(t *testing.T) {
	teamsEnv(t)
	p, db := teamSetup(t)
	var total int
	if err := db.QueryRow(`SELECT count(*) FROM requests`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	for _, who := range []gateway.Identity{ownerA, peerA, adminA, adminB, ownerB} {
		sc, err := p.Visible(as(who), "requests")
		if err != nil {
			t.Fatal(err)
		}
		cond, args, _ := sc.Where("requests")
		if !strings.HasPrefix(cond, "(") || !strings.HasSuffix(cond, ")") {
			t.Fatalf("the condition %q is not parenthesised", cond)
		}
		var in, out int
		if err := db.QueryRow(`SELECT count(*) FROM requests WHERE `+cond, args...).Scan(&in); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM requests WHERE NOT `+cond, args...).Scan(&out); err != nil {
			t.Fatal(err)
		}
		if in+out != total {
			t.Errorf("%s: %d rows match the condition and %d its negation, of %d", who.Email, in, out, total)
		}
	}
}

// An app that declares teams starts only with the setting that confirms
// the server's gateway signs a team claim for this app, and with the
// signed assertion enforced.
func TestTeamsNeedsTheSetting(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(teamSchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(teamManifest))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"", "1", "yes", "TRUE"} {
		t.Setenv(SettingTeam, v)
		if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), SettingTeam+"=true") {
			t.Fatalf("%s=%q: %v, want a refusal naming the setting", SettingTeam, v, err)
		}
	}
	t.Setenv(SettingTeam, "true")
	// The team comes only from the verified assertion, so the app also
	// needs the assertion enforced.
	for _, mode := range []string{"", "off", "warn", "enforcing"} {
		t.Setenv(gateway.EnvAssertion, mode)
		if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), gateway.EnvAssertion+"=enforce") {
			t.Fatalf("%s=%q: %v, want a refusal naming enforce", gateway.EnvAssertion, mode, err)
		}
	}
	t.Setenv(gateway.EnvAssertion, "enforce")
	if _, err := New(context.Background(), db, m); err != nil {
		t.Fatalf("with both settings: %v", err)
	}
	// An app without teams needs neither.
	t.Setenv(SettingTeam, "")
	t.Setenv(gateway.EnvAssertion, "")
	plain, err := manifest.Parse([]byte(testManifest))
	if err != nil {
		t.Fatal(err)
	}
	pdb, err := sqlitex.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pdb.Close() })
	if _, err := pdb.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), pdb, plain); err != nil {
		t.Fatalf("an app without teams: %v", err)
	}
}

// New tells the router to read the team only when app.yaml declares
// teams and New succeeds. The record is set once for the process, so each
// case runs in a child process.
func TestNewRequiresTeamsOnlyWhenDeclared(t *testing.T) {
	if c := os.Getenv("OWNERSHIP_TEAMS_CHILD"); c != "" {
		if gateway.TeamsRequired() {
			t.Fatal("teams was required before New")
		}
		switch c {
		case "plain":
			setup(t)
			if gateway.TeamsRequired() {
				t.Fatal("New on an app without teams required it")
			}
		case "team-scoped":
			teamSetup(t)
			if !gateway.TeamsRequired() {
				t.Fatal("New on an app that declares teams did not require it")
			}
		case "refused":
			t.Setenv(SettingTeam, "")
			db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(teamSchema); err != nil {
				t.Fatal(err)
			}
			m, _ := manifest.Parse([]byte(teamManifest))
			if _, err := New(context.Background(), db, m); err == nil {
				t.Fatal("New started without the setting")
			}
			if gateway.TeamsRequired() {
				t.Fatal("a refused New required teams")
			}
		}
		return
	}
	for _, c := range []string{"plain", "team-scoped", "refused"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestNewRequiresTeamsOnlyWhenDeclared$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), "OWNERSHIP_TEAMS_CHILD="+c)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestNewRequiresTeamsOnlyWhenDeclared") {
			t.Fatalf("%s: %v\n%s", c, err, out)
		}
	}
}

// The person is verified too: an identity built by app code, or swapped in
// after the router verified another, names an address and roles that nothing
// checked, so it cannot act as another person in the same team.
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

// An app that declares no teams does not start on a server that says its
// gateway signs a team claim for the app: with no teams declared, a rule such
// as managed:admin would cover every team's records. An app on a server that
// sends no team claim starts as before.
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

	// Either name of the setting, or both, says the gateway signs team
	// claims; the old name is read until v0.30.0.
	for _, names := range [][]string{{gateway.EnvSendsTeam}, {gateway.EnvSendsTenant}, {gateway.EnvSendsTeam, gateway.EnvSendsTenant}} { // retired-term-ok: deprecated alias
		t.Setenv(gateway.EnvSendsTeam, "")
		t.Setenv(gateway.EnvSendsTenant, "") // retired-term-ok: deprecated alias
		for _, n := range names {
			t.Setenv(n, "true")
		}
		_, err := New(ctx, db, p)
		if !errors.Is(err, ErrTeamsUndeclared) {
			t.Fatalf("%v set: %v, want ErrTeamsUndeclared", names, err)
		}
		for _, want := range []string{"teams:", "team:", gateway.EnvSendsTeam} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the message %q does not name %q", err, want)
			}
		}
	}
	t.Setenv(gateway.EnvSendsTeam, "")
	t.Setenv(gateway.EnvSendsTenant, "") // retired-term-ok: deprecated alias

	// A server that sends no team claim leaves the app as it was, whether
	// the setting is unset, empty or anything but exactly "true".
	for _, v := range []string{"", "false", "1", "TRUE"} {
		t.Setenv(gateway.EnvSendsTeam, v)
		t.Setenv(gateway.EnvSendsTenant, v) // retired-term-ok: deprecated alias
		if _, err := New(ctx, db, p); err != nil {
			t.Errorf("%s=%q: %v, want the app to start", SettingTeam, v, err)
		}
	}
}

// A team app starts with either name of the setting, and with neither it is
// refused.
func TestTeamsAcceptsEitherNameOfTheSetting(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(teamSchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(teamManifest))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(gateway.EnvAssertion, "enforce")
	for _, c := range []struct {
		team, old string
		ok        bool
	}{{"true", "", true}, {"", "true", true}, {"true", "true", true}, {"", "", false}, {"false", "", false}} {
		t.Setenv(gateway.EnvSendsTeam, c.team)
		t.Setenv(gateway.EnvSendsTenant, c.old) // retired-term-ok: deprecated alias
		_, err := New(context.Background(), db, m)
		if (err == nil) != c.ok {
			t.Errorf("%s=%q and the old name %q: %v, want ok=%v", gateway.EnvSendsTeam, c.team, c.old, err, c.ok)
		}
	}
}

// An app whose teams keep their records in files is read by package
// teamstore, and ownership says so and starts nothing.
func TestOwnershipRefusesTeamFiles(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nteams:\n  label: Team\n  storage: files\nrecords:\n  - table: requests\n    label: Requests\n    owner: author_email\n    read: private\n    change: private\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "NewWithStore") {
		t.Fatalf("New: %v, want a refusal that names NewWithStore", err)
	}
}
