// target: manifest (package manifest_test)
//
// Reviewer tests for C1: manifest.Parse refuses every declaration that
// would leave the team declaration incomplete.
package manifest_test

import (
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
    read: managed:admin
    change: managed:admin
`

func rvParse(body string) (*manifest.Manifest, error) {
	return manifest.Parse([]byte(rvHead + body))
}

func TestTeamsDeclaration(t *testing.T) {
	for _, c := range []struct {
		name, section string
		ok            bool
	}{
		{"without teams", "", true}, {"team files", rvTeams, true}, {"missing label", "teams: {}\n", false}, {"empty label", "teams: {label: ''}\n", false}, {"misspelt setting", "teems: {label: Team}\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, err := rvParse(c.section + "records:\n" + rvRequests)
			if (err == nil) != c.ok {
				t.Fatalf("parse: %v", err)
			}
			if err == nil && m.TeamScoped() != (c.section != "") {
				t.Fatalf("team scope: %v", m.TeamScoped())
			}
		})
	}
}
