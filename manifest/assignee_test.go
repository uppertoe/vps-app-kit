package manifest

import (
	"strings"
	"testing"
)

const assignedManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
teams:
  label: Team
  storage: files
roles:
  - name: admin
    label: Administrator
  - name: volunteer
    label: Volunteer
records:
  - table: requests
    label: Requests
    owner: author_email
    read: managed:admin
    change: managed:admin
    assignee: {column: assignee_email, role: volunteer}
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
`

func TestAssigneeDeclaration(t *testing.T) {
	m, err := Parse([]byte(assignedManifest))
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"requests", "comments"} {
		root, ok := m.AssignmentRoot(table)
		if !ok || root.Table != "requests" || root.Assignee.Column != "assignee_email" || root.Assignee.Role != "volunteer" {
			t.Errorf("root of %s: %+v", table, root)
		}
	}
	for _, tc := range []struct{ old, new string }{
		{"assignee_email", "author_email"}, {"assignee_email", "id"}, {"assignee_email", "bad-name"},
		{"role: volunteer}", "role: admin}"}, {"role: volunteer}", "role: missing}"}, {"role: volunteer}", "role: user}"},
		{"change: managed:admin", "change: private"}, {"read: managed:admin", "read: public"},
		{"storage: files", "storage: rows"}, {"    owner: author_email", "    owner: author_email\n    scope: app"},
		{"    parent: request_id", "    parent: request_id\n    assignee: {column: assigned, role: volunteer}"},
		{"    label: Volunteer", "    label: Volunteer\n    card: true"},
		{"    label: Administrator", "    label: Administrator\n    card: true"},
		{"    owner: author_email", "    owner: author_email\n    read_flag: shown"},
		{"column: assignee_email", "colum: assignee_email"},
	} {
		src := strings.Replace(assignedManifest, tc.old, tc.new, 1)
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("accepted %q in place of %q", tc.new, tc.old)
		}
	}
}
