// target: manifest (package manifest_test)
//
// Reviewer tests for C1: manifest.Parse refuses every declaration that
// would leave a table outside the team condition.
package manifest_test

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const rvHead = `name: teamdemo
title: Team demo
subdomain: teamdemo
data_class: personal
roles:
  - name: admin
    label: Administrator
`

const rvTeams = `teams:
  label: Team
`

const rvRequests = `  - table: requests
    label: Requests
    owner: author_email
    team: team
    read: managed:admin
    change: managed:admin
`

func rvParse(body string) (*manifest.Manifest, error) {
	return manifest.Parse([]byte(rvHead + body))
}

func TestTeamsParsesAndReportsTeamScoped(t *testing.T) {
	m, err := rvParse(rvTeams + "records:\n" + rvRequests)
	if err != nil {
		t.Fatal(err)
	}
	if !m.TeamScoped() || m.Teams.Label != "Team" {
		t.Fatalf("TeamScoped %v, Teams %+v", m.TeamScoped(), m.Teams)
	}
	if r, _ := m.RecordFor("requests"); r.Team != "team" {
		t.Errorf("team column %q", r.Team)
	}
	plain, err := rvParse("records:\n" + strings.ReplaceAll(rvRequests, "    team: team\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	if plain.TeamScoped() {
		t.Error("a manifest without teams reports TeamScoped")
	}
}

func TestTeamsRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		body string
	}{
		{"a table without a team column under teams",
			rvTeams + "records:\n" + rvRequests + `  - table: notes
    label: Notes
    owner: author_email
    read: private
    change: private
`},
		{"a child table without its own team column",
			rvTeams + "records:\n" + rvRequests + `  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
`},
		{"a team column without teams",
			"records:\n" + rvRequests},
		{"a baseline without teams",
			"records:\n" + `  - table: resources
    label: Resources
    baseline: true
    read: public
    change: role:admin
    reason: Shared resources
`},
		{"teams with an empty label",
			"teams:\n  label: \"\"\nrecords:\n" + rvRequests},
		{"teams with no label",
			"teams: {}\nrecords:\n" + rvRequests},
		{"a team column that is not a plain SQLite name",
			rvTeams + "records:\n" + strings.Replace(rvRequests, "team: team", `team: "team; DROP TABLE requests"`, 1)},
		{"a team column that is the owner column",
			rvTeams + "records:\n" + strings.Replace(rvRequests, "team: team", "team: author_email", 1)},
		{"a team column that is the id",
			rvTeams + "records:\n" + strings.Replace(rvRequests, "team: team", "team: id", 1)},
		{"a team column that is the read flag",
			rvTeams + "records:\n" + `  - table: recipes
    label: Recipes
    owner: author_email
    team: shared
    read: private
    change: private
    read_flag: shared
    reason: Shared recipes
`},
		{"a team column that is the parent column",
			rvTeams + "records:\n" + rvRequests + `  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
    team: request_id
`},
		{"a team column that is recorded_by",
			rvTeams + "records:\n" + `  - table: loans
    label: Loans
    owner: borrower_email
    team: lent_by
    read: managed:admin
    change: role:admin
    create: on_behalf:admin
    recorded_by: lent_by
`},
	} {
		if _, err := rvParse(c.body); err == nil {
			t.Errorf("Parse accepted %s", c.name)
		}
	}
}

// A misspelt key must not quietly turn teams off: an unknown top-level
// key such as "teams:" or a record key "tennant:" is refused, so the
// app is not left believing it is confined.
func TestMisspeltTeamsKeysAreRefused(t *testing.T) {
	for name, body := range map[string]string{
		"teams":     "teams:\n  label: Team\nrecords:\n" + strings.ReplaceAll(rvRequests, "    team: team\n", ""),
		"tennant":   rvTeams + "records:\n" + strings.Replace(rvRequests, "team: team", "tennant: team", 1),
		"base_line": rvTeams + "records:\n" + rvRequests + "    base_line: true\n",
		"Team case": rvTeams + "records:\n" + strings.Replace(rvRequests, "team: team", "Team: team", 1),
	} {
		if _, err := rvParse(body); err == nil {
			t.Errorf("Parse accepted the misspelling %s", name)
		}
	}
}
