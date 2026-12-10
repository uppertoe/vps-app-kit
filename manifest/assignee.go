package manifest

import "fmt"

// Assignee names the column holding the current worker's address and the
// person's role required to act on that assignment.
type Assignee struct {
	Column string `yaml:"column"`
	Role   string `yaml:"role"`
}

// ValidateAssignee checks an assignment declaration, including one supplied
// directly to a policy by Go code.
func (m *Manifest) ValidateAssignee(r Record) error {
	a := r.Assignee
	if a == nil {
		return nil
	}
	kind, manager, ok := ParseMode(r.Read)
	switch {
	case !m.TeamFiles() || (r.Scope != "" && r.Scope != ScopeTeam) || r.IsChild() || r.Parent != "" || r.ReadFlag != "" || r.Baseline || r.Team != "":
		return fmt.Errorf("%s: assignee needs a root team-file table with no shared read flag or baseline", r.Table)
	case !ok || kind != ModeManaged || r.Change != r.Read || !SQLiteName.MatchString(r.Owner) || r.OnBehalf() || r.RecordedBy != "":
		return fmt.Errorf("%s: assignee needs an owner and the same managed role for read and change", r.Table)
	case !SQLiteName.MatchString(a.Column) || a.Column == r.IDColumn() || a.Column == r.Owner:
		return fmt.Errorf("%s: assignee.column must name a separate column from the key and owner", r.Table)
	}
	if manager != a.Role && a.Role != "user" && manager != "user" {
		workerOK, managerOK := false, false
		for _, role := range m.Roles {
			if !role.Card && roleNameRe.MatchString(role.Name) {
				workerOK = workerOK || role.Name == a.Role
				managerOK = managerOK || role.Name == manager
			}
		}
		if workerOK && managerOK {
			return nil
		}
	}
	return fmt.Errorf("%s: assignee.role and the managed role must name distinct declared roles held by people", r.Table)
}

// AssignmentRoot returns the assigned table whose rules apply to a record,
// either its own table or an ancestor. A table without assignment returns false.
func (m *Manifest) AssignmentRoot(table string) (Record, bool) {
	for range len(m.Records) {
		r, ok := m.RecordFor(table)
		if !ok {
			break
		}
		if r.Assignee != nil {
			return r, true
		}
		if !r.IsChild() {
			break
		}
		table = r.ChildOf
	}
	return Record{}, false
}
