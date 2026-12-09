// target: internal/c1reviewer/teams (package teams_test)
//
// Start-up refusals. A teams app that cannot be sure where its team
// comes from, or whose team column could compare two teams as equal,
// does not start.
package teams_test

import (
	"context"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// newOneTable starts the fixture app with the requests table declared by
// requestsDDL and every other table as in testdata/teams/schema.sql. The
// whole fixture manifest is used, because this package's Unrestricted
// values name its tables and New refuses an undeclared one.
func newOneTable(t *testing.T, requestsDDL string) error {
	t.Helper()
	db := openDB(t, withRequests(t, requestsDDL))
	_, err := ownership.New(context.Background(), db, teamsManifest(t))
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

func TestStartRefusedWithoutTheTeamSetting(t *testing.T) {
	for _, v := range []string{"", "false", "0", "no", "off"} {
		t.Run("GATEWAY_SENDS_TENANT="+v, func(t *testing.T) {
			t.Setenv(ownership.SettingTeam, v)
			t.Setenv(gateway.EnvAssertion, "enforce")
			if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT)`); err == nil {
				t.Error("a teams app started without GATEWAY_SENDS_TENANT=true")
			}
		})
	}
}

func TestStartRefusedUnlessAssertionIsEnforced(t *testing.T) {
	for _, mode := range []string{"", "off", "warn", "WARN", "enforce-ish"} {
		t.Run("GATEWAY_ASSERTION="+mode, func(t *testing.T) {
			t.Setenv(ownership.SettingTeam, "true")
			t.Setenv(gateway.EnvAssertion, mode)
			if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT)`); err == nil {
				t.Errorf("a teams app started with GATEWAY_ASSERTION=%q", mode)
			}
		})
	}
}

func TestStartsWithBothSettings(t *testing.T) {
	teamsEnv(t)
	if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
}

// Numeric affinity stores '100', '0100' and '1e2' as one value, and a
// column without TEXT affinity compares a text team with a number. Every
// such column is refused.
func TestStartRefusedForNumericAffinityTeamColumns(t *testing.T) {
	teamsEnv(t)
	for _, typ := range []string{
		"INTEGER", "INT", "BIGINT", "NUMERIC", "REAL", "DOUBLE", "FLOAT", "BOOLEAN", "DATE",
		"DECIMAL(10,5)", "", "BLOB", "STRING", "TXT", "TEKST", "FLOATING POINT", "TEXTINT", "ANY",
	} {
		name := typ
		if name == "" {
			name = "no type" // a subtest named "" shares its parent's temporary directory
		}
		t.Run(name, func(t *testing.T) {
			err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team `+typ+`)`)
			if err == nil {
				t.Errorf("a team column declared %q was accepted", typ)
			}
		})
	}
}

// A STRICT table declared ANY keeps numbers as numbers; refused too.
func TestStartRefusedForStrictAnyTeamColumn(t *testing.T) {
	teamsEnv(t)
	if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team ANY) STRICT`); err == nil {
		t.Error("a STRICT ANY team column was accepted")
	}
}

// A collation other than BINARY makes two different teams compare equal
// (NOCASE: 'Alpha' = 'alpha'; RTRIM: 'alpha ' = 'alpha'). The design note
// does not mention collations; see FINDINGS.md.
func TestStartRefusedForCollatedTeamColumns(t *testing.T) {
	teamsEnv(t)
	for _, coll := range []string{"NOCASE", "RTRIM"} {
		t.Run(coll, func(t *testing.T) {
			if err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT COLLATE `+coll+`)`); err == nil {
				t.Errorf("a team column with COLLATE %s was accepted", coll)
			}
		})
	}
}

// Shows why the collation matters: even if start-up let it through, the
// padded and upper-case rows must stay unreachable.
func TestCollatedColumnWouldNotLeakIfAccepted(t *testing.T) {
	teamsEnv(t)
	db := openDB(t, withRequests(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT COLLATE NOCASE, body TEXT)`),
		`INSERT INTO requests VALUES (1, 'owner@example.org', 'ALPHA', 'x'), (2, 'owner@example.org', 'alpha ', 'y');`)
	p, err := ownership.New(context.Background(), db, teamsManifest(t))
	if err != nil {
		return // refused at start-up, as it should be
	}
	for _, id := range []int{1, 2} {
		if _, err := p.Check(as(ownerA), "requests", id, ownership.Read); err == nil {
			t.Errorf("alpha read request %d, whose team only collates equal to alpha", id)
		}
	}
}

func TestStartRefusedWhenTheTeamColumnIsMissing(t *testing.T) {
	teamsEnv(t)
	err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL)`)
	if err == nil || !strings.Contains(err.Error(), "team") {
		t.Errorf("a missing team column: %v", err)
	}
}

// A team column that is a generated or virtual column could be computed
// from a column the request writes. It is refused; see FINDINGS.md.
func TestStartRefusedForGeneratedTeamColumn(t *testing.T) {
	teamsEnv(t)
	err := newOneTable(t, `CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, raw TEXT, team TEXT GENERATED ALWAYS AS (lower(raw)) VIRTUAL)`)
	if err == nil {
		t.Error("a generated team column was accepted")
	}
}
