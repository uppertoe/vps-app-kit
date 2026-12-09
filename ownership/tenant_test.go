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

const tenantManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
tenancy:
  label: Workspace
records:
  - table: requests
    label: Requests
    owner: author_email
    tenant: workspace
    read: managed:admin
    change: managed:admin
  - table: resources
    label: Resources
    tenant: workspace
    baseline: true
    read: public
    change: role:admin
    reason: Everyone in a workspace sees the resources they may book
`

const tenantSchema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL);
CREATE TABLE resources (id INTEGER PRIMARY KEY, workspace TEXT, body TEXT NOT NULL);
`

var (
	ownerA = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Tenant: "ws-a"}
	peerA  = gateway.Identity{Email: "peer@example.org", Roles: []string{"user"}, Tenant: "ws-a"}
	adminA = gateway.Identity{Email: "admin@example.org", Roles: []string{"user", "admin"}, Tenant: "ws-a"}
	adminB = gateway.Identity{Email: "admin-b@example.org", Roles: []string{"user", "admin"}, Tenant: "ws-b"}
	// The same address in another tenant is another person's records.
	ownerB   = gateway.Identity{Email: "owner@example.org", Roles: []string{"user"}, Tenant: "ws-b"}
	noTenant = gateway.Identity{Email: "owner@example.org", Roles: []string{"user", "admin"}}
)

// Requests 1 and 2 are the owner's and the peer's in ws-a, 3 the owner's
// address in ws-b. Resource 1 is the baseline, 2 belongs to ws-a and 3 to
// ws-b.
// tenancyEnv sets the two settings an app that declares tenancy needs.
func tenancyEnv(t *testing.T) {
	t.Helper()
	t.Setenv(SettingTenant, "true")
	t.Setenv(gateway.EnvAssertion, "enforce")
}

func tenantSetup(t *testing.T) (*Policy, *sql.DB) {
	t.Helper()
	tenancyEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(tenantSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO requests(author_email, workspace, body) VALUES
		('owner@example.org', 'ws-a', 'r1'), ('peer@example.org', 'ws-a', 'r2'), ('owner@example.org', 'ws-b', 'r3');
		INSERT INTO resources(workspace, body) VALUES (NULL, 'baseline'), ('ws-a', 'a'), ('ws-b', 'b');`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(tenantManifest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, db
}

func TestTenantCheck(t *testing.T) {
	p, _ := tenantSetup(t)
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
		{"admin reads peer's request in the same tenant", as(adminA), "requests", 2, Read, true},
		{"admin edits peer's request in the same tenant", as(adminA), "requests", 2, Edit, true},
		{"admin of another tenant reads the request", as(adminB), "requests", 1, Read, false},
		{"admin of another tenant edits the request", as(adminB), "requests", 1, Edit, false},
		{"the same address in another tenant", as(ownerB), "requests", 1, Read, false},
		{"the same address reaches its own tenant's record", as(ownerB), "requests", 3, Read, true},
		{"a person with no tenant", as(noTenant), "requests", 1, Read, false},
		{"anonymous", context.Background(), "requests", 1, Read, false},
		{"everyone reads the baseline", as(ownerA), "resources", 1, Read, true},
		{"anonymous reads the baseline", context.Background(), "resources", 1, Read, true},
		{"anonymous reads a tenant's resource", context.Background(), "resources", 2, Read, false},
		{"nobody edits the baseline, not even an admin", as(adminA), "resources", 1, Edit, false},
		{"admin edits own tenant's resource", as(adminA), "resources", 2, Edit, true},
		{"admin edits another tenant's resource", as(adminA), "resources", 3, Edit, false},
		{"a member reads another tenant's public resource", as(ownerA), "resources", 3, Read, false},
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
// tenant. Only the team the kit verified counts: an identity that names a
// tenant nobody verified names no team, and reaches no team's row, nor does
// one that names a different tenant from the one verified. (The independent
// review of the verified-team change forged team B this way.)
func TestTenantIgnoresAnIdentityNobodyVerified(t *testing.T) {
	p, db := tenantSetup(t)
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

func TestTenantVisible(t *testing.T) {
	p, db := tenantSetup(t)
	for _, c := range []struct {
		name, table, want string
		ctx               context.Context
	}{
		{"admin lists own tenant", "requests", "r1,r2", as(adminA)},
		{"admin of another tenant sees only that tenant", "requests", "r3", as(adminB)},
		{"owner lists own", "requests", "r1", as(ownerA)},
		{"same address in another tenant", "requests", "r3", as(ownerB)},
		{"no tenant", "requests", "", as(noTenant)},
		{"baseline and own tenant", "resources", "baseline,a", as(ownerA)},
		{"baseline and the other tenant", "resources", "baseline,b", as(adminB)},
		{"anonymous sees the baseline only", "resources", "baseline", context.Background()},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := listed(t, p, db, c.ctx, c.table); got != c.want {
				t.Fatalf("listed %q, want %q", got, c.want)
			}
		})
	}
}

func TestTenantCreate(t *testing.T) {
	p, _ := tenantSetup(t)
	g, err := p.Create(as(ownerA), "requests")
	if err != nil {
		t.Fatal(err)
	}
	if tn, err := g.Tenant("requests"); err != nil || tn != "ws-a" {
		t.Fatalf("Tenant = %q, %v; want ws-a", tn, err)
	}
	if _, err := g.Tenant("resources"); !errors.Is(err, ErrNoGrant) {
		t.Fatalf("a grant for another table: %v, want ErrNoGrant", err)
	}
	if _, err := p.Create(as(noTenant), "requests"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a person with no tenant created a record: %v", err)
	}
	resetRegistry(t)
	every := Unrestricted("requests", "The test of a record added without a tenant")
	g2 := every.CreateFor("owner@example.org")
	// The grant allows nothing, so a store cannot insert a record with no
	// tenant from it.
	if _, err := g2.Owner("requests"); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("Owner on CreateFor's grant: %v, want ErrNoTenant", err)
	}
	if _, err := g2.Tenant("requests"); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("Tenant on CreateFor's grant: %v, want ErrNoTenant", err)
	}
	for _, bad := range []string{"", "0100", "Tenant-A", "a b"} {
		if _, err := every.CreateForTenant("owner@example.org", bad).Tenant("requests"); !errors.Is(err, ErrNoTenant) {
			t.Fatalf("CreateForTenant(%q): %v, want ErrNoTenant", bad, err)
		}
	}
	g3 := every.CreateForTenant("owner@example.org", "ws-b")
	if tn, err := g3.Tenant("requests"); err != nil || tn != "ws-b" {
		t.Fatalf("CreateForTenant: %q, %v", tn, err)
	}
	// A grant made outside the package with a tenant the gateway would
	// never name is refused by Tenant, whatever made it.
	if _, err := (Grant{table: "requests", action: create, owner: "a@example.org", tenant: "100"}).Tenant("requests"); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("a grant with a numeric tenant: %v, want ErrNoTenant", err)
	}
}

// The record moves to another tenant between the check and the write; a
// write built with Where must not touch it.
func TestTenantWhereRefusesARecordThatMoved(t *testing.T) {
	p, db := tenantSetup(t)
	g, err := p.Check(as(adminA), "requests", 2, Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE requests SET workspace = 'ws-b' WHERE id = 2`); err != nil {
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

// A read flag shares a record within its tenant, never across tenants.
func TestTenantReadFlagStaysInTenant(t *testing.T) {
	tenancyEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE recipes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, shared INTEGER, body TEXT);
		INSERT INTO recipes(author_email, workspace, shared, body) VALUES ('owner@example.org', 'ws-a', 1, 'x');`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(`name: demo
title: Demo
subdomain: demo
data_class: personal
tenancy: {label: Workspace}
records:
  - {table: recipes, label: Recipes, owner: author_email, tenant: workspace, read: private, change: private, read_flag: shared, reason: Authors share recipes}
`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(as(peerA), "recipes", 1, Read); err != nil {
		t.Fatalf("a shared recipe in the same tenant was refused: %v", err)
	}
	if _, err := p.Check(as(adminB), "recipes", 1, Read); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a shared recipe reached another tenant: %v", err)
	}
}

func TestTenancyManifest(t *testing.T) {
	head := "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n"
	for name, c := range map[string]struct{ yaml, want string }{
		"tenancy without a tenant column": {head + "tenancy: {label: Workspace}\nrecords:\n  - {table: a, label: A, owner: o, read: private, change: private}\n", "must name the column that holds its tenant"},
		"a tenant column without tenancy": {head + "records:\n  - {table: a, label: A, owner: o, tenant: w, read: private, change: private}\n", "declares no tenancy"},
		"baseline without tenancy":        {head + "records:\n  - {table: a, label: A, owner: o, baseline: true, read: private, change: private}\n", "baseline needs tenancy"},
		"the tenant is the owner":         {head + "tenancy: {label: Workspace}\nrecords:\n  - {table: a, label: A, owner: o, tenant: o, read: private, change: private}\n", "its own column"},
		"tenancy without a label":         {head + "tenancy: {label: \"\"}\nrecords:\n  - {table: a, label: A, owner: o, tenant: w, read: private, change: private}\n", "tenancy.label"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := manifest.Parse([]byte(c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
		})
	}
}

func TestTenantNewChecksTheColumn(t *testing.T) {
	tenancyEnv(t)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT, body TEXT); CREATE TABLE resources (id INTEGER PRIMARY KEY, workspace TEXT, body TEXT);`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(tenantManifest))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), "requests.workspace") {
		t.Fatalf("got %v, want the missing tenant column named", err)
	}
}

// With numeric affinity SQLite stores "100", "0100" and "1e2" as the same
// value, so three tenants would share their records. New refuses a tenant
// column without TEXT affinity.
func TestTenantColumnNeedsTextAffinity(t *testing.T) {
	tenancyEnv(t)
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
tenancy: {label: Workspace}
records:
  - {table: items, label: Items, owner: author_email, tenant: workspace, read: private, change: private}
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
			if _, err := db.Exec(`DROP TABLE IF EXISTS items; CREATE TABLE items (id INTEGER PRIMARY KEY, author_email TEXT, workspace ` + typ + `, body TEXT)`); err != nil {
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
// negates or combines it cannot separate the tenant clause from the rest.
func TestTenantConditionIsParenthesised(t *testing.T) {
	tenancyEnv(t)
	p, db := tenantSetup(t)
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

// An app that declares tenancy starts only with the setting that confirms
// the server's gateway signs a tenant claim for this app, and with the
// signed assertion enforced.
func TestTenancyNeedsTheSetting(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(tenantSchema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(tenantManifest))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"", "1", "yes", "TRUE"} {
		t.Setenv(SettingTenant, v)
		if _, err := New(context.Background(), db, m); err == nil || !strings.Contains(err.Error(), SettingTenant+"=true") {
			t.Fatalf("%s=%q: %v, want a refusal naming the setting", SettingTenant, v, err)
		}
	}
	t.Setenv(SettingTenant, "true")
	// The tenant comes only from the verified assertion, so the app also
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
	// An app without tenancy needs neither.
	t.Setenv(SettingTenant, "")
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
		t.Fatalf("an app without tenancy: %v", err)
	}
}

// New tells the router to read the tenant only when app.yaml declares
// tenancy and New succeeds. The record is set once for the process, so each
// case runs in a child process.
func TestNewRequiresTenancyOnlyWhenDeclared(t *testing.T) {
	if c := os.Getenv("OWNERSHIP_TENANCY_CHILD"); c != "" {
		if gateway.TenancyRequired() {
			t.Fatal("tenancy was required before New")
		}
		switch c {
		case "plain":
			setup(t)
			if gateway.TenancyRequired() {
				t.Fatal("New on an app without tenancy required it")
			}
		case "tenanted":
			tenantSetup(t)
			if !gateway.TenancyRequired() {
				t.Fatal("New on an app that declares tenancy did not require it")
			}
		case "refused":
			t.Setenv(SettingTenant, "")
			db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(tenantSchema); err != nil {
				t.Fatal(err)
			}
			m, _ := manifest.Parse([]byte(tenantManifest))
			if _, err := New(context.Background(), db, m); err == nil {
				t.Fatal("New started without the setting")
			}
			if gateway.TenancyRequired() {
				t.Fatal("a refused New required tenancy")
			}
		}
		return
	}
	for _, c := range []string{"plain", "tenanted", "refused"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestNewRequiresTenancyOnlyWhenDeclared$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), "OWNERSHIP_TENANCY_CHILD="+c)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestNewRequiresTenancyOnlyWhenDeclared") {
			t.Fatalf("%s: %v\n%s", c, err, out)
		}
	}
}

// The person is verified too: an identity built by app code, or swapped in
// after the router verified another, names an address and roles that nothing
// checked, so it cannot act as another person in the same team.
func TestPersonIsTakenFromTheVerifiedValue(t *testing.T) {
	boss := gateway.Identity{Email: "boss@example.org", Roles: []string{"user", "admin"}, Tenant: "ws-a"}
	ctx := verified.MarkPerson(verified.Mark(context.Background(), "ws-a"), "ann@example.org", []string{"user"})
	got := identity(gateway.WithIdentity(ctx, boss))
	if got.Email != "ann@example.org" || strings.Join(got.Roles, ",") != "user" {
		t.Fatalf("a swapped identity acted as %q with %v", got.Email, got.Roles)
	}
	got = identity(gateway.WithIdentity(verified.Mark(context.Background(), "ws-a"), boss))
	if got.Email != "" || len(got.Roles) != 0 {
		t.Fatalf("an identity nobody verified acted as %q with %v", got.Email, got.Roles)
	}
}
