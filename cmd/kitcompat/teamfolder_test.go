package main

import (
	"strings"
	"testing"
)

// A team's migrations are append-only like the app's: editing one that the
// base has, in the team folder, is refused.
func TestTeamMigrationsAreAppendOnly(t *testing.T) {
	a := newApp(t)
	a.release1("internal/store", composeMap("compatible"))
	a.write("internal/store/team/0001_requests.sql", "CREATE TABLE requests (id TEXT PRIMARY KEY);\n")
	a.commit("a team migration")
	a.write("internal/store/team/0001_requests.sql", "CREATE TABLE requests (id TEXT PRIMARY KEY, extra TEXT);\n")
	r, err := checkAll(a.dir, "HEAD", "internal/store/migrations", "internal/store/team")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "internal/store/team/0001_requests.sql has changed") {
		t.Errorf("problems: %v", r.Problems)
	}
}
