package manifest

import (
	"strings"
	"testing"
)

const scopeBase = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
teams:
  label: Team
  storage: files
records:
  - table: requests
    label: Requests
    owner: author_email
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
  - table: categories
    label: Categories
    scope: app
    reason: The categories are the same list for every team
    read: public
    change: role:admin
`

func TestScopeInAnAppWithTeamFiles(t *testing.T) {
	m, err := Parse([]byte(scopeBase))
	if err != nil {
		t.Fatal(err)
	}
	if !m.TeamFiles() {
		t.Error("TeamFiles is false")
	}
	for table, want := range map[string]string{"requests": ScopeTeam, "comments": ScopeTeam, "categories": ScopeApp, "nothing": ""} {
		if got := m.ScopeOf(table); got != want {
			t.Errorf("ScopeOf(%s) = %q, want %q", table, got, want)
		}
	}
	rows, err := Parse([]byte(strings.Replace(strings.Replace(scopeBase, "  storage: files\n", "", 1), "    scope: app\n", "", 1) + ""))
	if err == nil {
		// no team column, so teams in rows refuses it, and ScopeOf is empty anyway
		t.Fatalf("parsed %+v", rows)
	}
}

func TestScopeRefusals(t *testing.T) {
	for name, c := range map[string]struct{ from, to, want string }{
		"app scope needs a reason":        {"    reason: The categories are the same list for every team\n", "", "reason says why"},
		"a team column with files":        {"    owner: author_email\n    read: managed:admin", "    owner: author_email\n    team: team\n    read: managed:admin", "no team column"},
		"a baseline with files":           {"    scope: app\n", "    scope: app\n    baseline: true\n", "no team column and no baseline"},
		"an unknown scope":                {"    scope: app\n", "    scope: shared\n", "scope must be team or app"},
		"an unknown storage":              {"  storage: files\n", "  storage: cloud\n", "teams.storage must be files or rows"},
		"scope with storage rows":         {"  storage: files\n", "  storage: rows\n", "scope needs teams with storage: files"},
		"scope with no teams":             {"teams:\n  label: Team\n  storage: files\n", "", "scope needs teams"},
		"app scope with a private read":   {"    read: public\n    change: role:admin\n", "    read: private\n    change: role:admin\n", "keys a record on the person's address alone"},
		"app scope with a managed change": {"    read: public\n    change: role:admin\n", "    read: public\n    change: managed:admin\n", "private, managed or on_behalf"},
		"app scope with on_behalf create": {"    read: public\n    change: role:admin\n", "    read: public\n    change: role:admin\n    create: on_behalf:admin\n    recorded_by: who\n", "private, managed or on_behalf"},
		"a child in another scope":        {"    child_of: requests\n    parent: request_id\n", "    child_of: categories\n    parent: category_id\n", "cannot cross from one database file to another"},
	} {
		t.Run(name, func(t *testing.T) {
			text := strings.Replace(scopeBase, c.from, c.to, 1)
			if text == scopeBase {
				t.Fatal("the test's edit changed nothing")
			}
			_, err := Parse([]byte(text))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, want a refusal saying %q", err, c.want)
			}
		})
	}
}

func TestAppScopeAdmitsPublicAndRoleModes(t *testing.T) {
	for _, modes := range []string{"    read: public\n    change: role:admin\n", "    read: role:admin\n    change: role:admin\n    create: role:admin\n", "    read: public\n    change: public\n"} {
		text := strings.Replace(scopeBase, "    read: public\n    change: role:admin\n", modes, 1)
		if _, err := Parse([]byte(text)); err != nil {
			t.Errorf("%q: %v", modes, err)
		}
	}
}
