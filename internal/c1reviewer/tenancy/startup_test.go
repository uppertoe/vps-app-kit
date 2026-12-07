// target: internal/c1reviewer/tenancy (package tenancy_test)
//
// Start-up refusals. A tenancy app that cannot be sure where its tenant
// comes from, or whose tenant column could compare two tenants as equal,
// does not start.
package tenancy_test

import (
	"context"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// newOneTable starts the fixture app with the requests table declared by
// requestsDDL and every other table as in testdata/tenancy/schema.sql. The
// whole fixture manifest is used, because this package's Unrestricted
// values name its tables and New refuses an undeclared one.
func newOneTable(t *testing.T, requestsDDL string) error {
	t.Helper()
	db := openDB(t, withRequests(t, requestsDDL))
	_, err := ownership.New(context.Background(), db, tenancyManifest(t))
	return err
}

func withRequests(t *testing.T, requestsDDL string) string {
	t.Helper()
	var keep []string
	for _, l := range strings.Split(readFixture(t, "schema.sql"), "\n") {
		if !strings.HasPrefix(l, "CREATE TABLE requests ") {
			keep = append(keep, l)
		}
	}
	return requestsDDL + ";\n" + strings.Join(keep, "\n")
}

func TestStartRefusedWithoutTheTenantSetting(t *testing.T) {
	for _, v := range []string{"", "false", "0", "no", "off"} {
		t.Run("GATEWAY_SENDS_TENANT="+v, func(t *testing.T) {
			t.Setenv(ownership.SettingTenant, v)
			t.Setenv(gateway.EnvAssertion, "enforce")
			if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT)`); err == nil {
				t.Error("a tenancy app started without GATEWAY_SENDS_TENANT=true")
			}
		})
	}
}

func TestStartRefusedUnlessAssertionIsEnforced(t *testing.T) {
	for _, mode := range []string{"", "off", "warn", "WARN", "enforce-ish"} {
		t.Run("GATEWAY_ASSERTION="+mode, func(t *testing.T) {
			t.Setenv(ownership.SettingTenant, "true")
			t.Setenv(gateway.EnvAssertion, mode)
			if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT)`); err == nil {
				t.Errorf("a tenancy app started with GATEWAY_ASSERTION=%q", mode)
			}
		})
	}
}

func TestStartsWithBothSettings(t *testing.T) {
	tenancyEnv(t)
	if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
}

// Numeric affinity stores '100', '0100' and '1e2' as one value, and a
// column without TEXT affinity compares a text tenant with a number. Every
// such column is refused.
func TestStartRefusedForNumericAffinityTenantColumns(t *testing.T) {
	tenancyEnv(t)
	for _, typ := range []string{
		"INTEGER", "INT", "BIGINT", "NUMERIC", "REAL", "DOUBLE", "FLOAT", "BOOLEAN", "DATE",
		"DECIMAL(10,5)", "", "BLOB", "STRING", "TXT", "TEKST", "FLOATING POINT", "TEXTINT", "ANY",
	} {
		name := typ
		if name == "" {
			name = "no type" // a subtest named "" shares its parent's temporary directory
		}
		t.Run(name, func(t *testing.T) {
			err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace `+typ+`)`)
			if err == nil {
				t.Errorf("a tenant column declared %q was accepted", typ)
			}
		})
	}
}

// A STRICT table declared ANY keeps numbers as numbers; refused too.
func TestStartRefusedForStrictAnyTenantColumn(t *testing.T) {
	tenancyEnv(t)
	if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace ANY) STRICT`); err == nil {
		t.Error("a STRICT ANY tenant column was accepted")
	}
}

// A collation other than BINARY makes two different tenants compare equal
// (NOCASE: 'Alpha' = 'alpha'; RTRIM: 'alpha ' = 'alpha'). The design note
// does not mention collations; see FINDINGS.md.
func TestStartRefusedForCollatedTenantColumns(t *testing.T) {
	tenancyEnv(t)
	for _, coll := range []string{"NOCASE", "RTRIM"} {
		t.Run(coll, func(t *testing.T) {
			if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT COLLATE `+coll+`)`); err == nil {
				t.Errorf("a tenant column with COLLATE %s was accepted", coll)
			}
		})
	}
}

// Shows why the collation matters: even if start-up let it through, the
// padded and upper-case rows must stay unreachable.
func TestCollatedColumnWouldNotLeakIfAccepted(t *testing.T) {
	tenancyEnv(t)
	db := openDB(t, withRequests(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT COLLATE NOCASE, body TEXT)`),
		`INSERT INTO requests VALUES (1, 'owner@example.org', 'ALPHA', 'x'), (2, 'owner@example.org', 'alpha ', 'y');`)
	p, err := ownership.New(context.Background(), db, tenancyManifest(t))
	if err != nil {
		return // refused at start-up, as it should be
	}
	for _, id := range []int{1, 2} {
		if _, err := p.Check(as(ownerA), "requests", id, ownership.Read); err == nil {
			t.Errorf("alpha read request %d, whose tenant only collates equal to alpha", id)
		}
	}
}

func TestStartRefusedWhenTheTenantColumnIsMissing(t *testing.T) {
	tenancyEnv(t)
	err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL)`)
	if err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Errorf("a missing tenant column: %v", err)
	}
}

// A tenant column that is a generated or virtual column could be computed
// from a column the request writes. It is refused; see FINDINGS.md.
func TestStartRefusedForGeneratedTenantColumn(t *testing.T) {
	tenancyEnv(t)
	err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, raw TEXT, workspace TEXT GENERATED ALWAYS AS (lower(raw)) VIRTUAL)`)
	if err == nil {
		t.Error("a generated tenant column was accepted")
	}
}
