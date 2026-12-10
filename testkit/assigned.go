package testkit

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// Markers for a root and its children share this fixture value. Expectations
// come from the assignment testkit seeded, independently of the policy.
type fixtureAssignment struct{ key, email string }

func (m markerInfo) root() markerInfo {
	for m.parent != nil {
		m = *m.parent
	}
	return m
}

func (m markerInfo) rootAssignment() *fixtureAssignment { return m.root().assignment }

func (m markerInfo) assignedTo(who Identity) bool {
	a := m.rootAssignment()
	return a != nil && who.Named() && who.Email == a.email
}

func (r *runner) cellAllows(cell Cell, who Identity, owner string, flagged bool, m markerInfo) bool {
	if cell == Assigned {
		return m.assignedTo(who)
	}
	return permits(cell, who.Key, owner, flagged)
}

// The column heading may name the role or its label in the manifest.
func (r *runner) workerColumn(key string, root manifest.Record) bool {
	header, ok := strings.CutPrefix(key, RolePrefix)
	if !ok {
		return false
	}
	for _, role := range r.o.Manifest.Roles {
		if role.Name == root.Assignee.Role {
			return strings.EqualFold(header, role.Name) || strings.EqualFold(header, role.Label)
		}
	}
	return false
}

func (r *runner) checkAssignedCells(t *testing.T, matrix *Matrix, actions map[string]Action) {
	t.Helper()
	for _, row := range matrix.Rows {
		a := actions[row.ID]
		root, hasAssignment := r.o.Manifest.AssignmentRoot(a.table)
		hasWorker := false
		for _, key := range row.Columns {
			isWorker := hasAssignment && r.workerColumn(key, root)
			hasWorker = hasWorker || isWorker
			if row.Cells[key] != Assigned {
				continue
			}
			if !isWorker || a.kind == onCreate || a.kind == onCreateOnBehalf || !r.ids[key].Named() || r.isManager(r.ids[key], root) {
				t.Fatalf("matrix fixture: assigned on %s in %s needs the assignee role on a team record, list or child creation", key, row.ID)
			}
		}
		if hasAssignment && !hasWorker {
			t.Fatalf("matrix fixture: the %s row needs a column for the %s role declared on %s", row.ID, root.Assignee.Role, root.Table)
		}
	}
}

func (r *runner) isManager(who Identity, root manifest.Record) bool {
	_, role, _ := manifest.ParseMode(root.Change)
	return holds(who, role)
}

func (r *runner) assignmentCases(table string, who Identity) []string {
	root, ok := r.o.Manifest.AssignmentRoot(table)
	if !ok || !who.Named() {
		return []string{""}
	}
	peer := "role-" + root.Assignee.Role + "@example.org"
	if who.Email == peer {
		peer = "second-" + peer
	}
	return []string{"", peer, who.Email}
}

func (r *runner) assign(t *testing.T, table, key, email string) {
	t.Helper()
	m := r.info[table+"\x00"+key]
	if m == nil {
		return
	}
	root := m.root()
	if root.assignment == nil {
		return
	}
	rec, _ := r.o.Manifest.RecordFor(root.table)
	ctx := r.ids[root.owner].Context(t.Context())
	var value any
	if email != "" {
		value = email
	}
	q := `UPDATE "` + rec.Table + `" SET "` + rec.Assignee.Column + `" = ? WHERE "` + rec.IDColumn() + `" = ?`
	if err := r.o.TeamStore.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, q, value, root.assignment.key)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n != 1 {
			return fmt.Errorf("expected one row, updated %d", n)
		}
		return err
	}); err != nil {
		t.Fatalf("matrix fixture: assigning %s: %v", root.table, err)
	}
	root.assignment.email = email
}

func (r *runner) checkAssignment(t *testing.T, what string, who Identity, m markerInfo, writeAllowed bool) {
	t.Helper()
	root := m.root()
	a := root.assignment
	if a == nil {
		return
	}
	rec, _ := r.o.Manifest.RecordFor(root.table)
	var got sql.NullString
	q := `SELECT "` + rec.Assignee.Column + `" FROM "` + rec.Table + `" WHERE "` + rec.IDColumn() + `" = ?`
	err := r.scan(t, root.table, a.key, q, []any{a.key}, []any{&got})
	if err == sql.ErrNoRows {
		return
	}
	if err != nil {
		t.Fatalf("matrix fixture: reading assignment: %v", err)
	}
	if writeAllowed && r.isManager(who, rec) {
		if normalized, ok := ownership.PlainAddress(got.String); got.Valid && (!ok || normalized != got.String) {
			fail(t, "%s saved a noncanonical assignee address on %s", what, root.table)
		}
		a.email = got.String
		return
	}
	if got.String != a.email || got.Valid != (a.email != "") {
		fail(t, "%s changed the assignment on %s", what, root.table)
	}
}

// The same named person can hold the role in both teams. A record in
// their second team must remain available even if the first file is open.
func (r *runner) checkOwnFile(t *testing.T, id string, a Action, who Identity, cell Cell) {
	if _, ok := r.o.Manifest.AssignmentRoot(a.table); !ok || !who.Named() || cell == No || who.Key == Outsider {
		return
	}
	other := who
	other.Team, other.Tenant = TeamB, TeamB
	other.Key = TeamB + "/" + who.Key
	r.ids[other.Key] = other
	r.onOne(t, id, a, other, cell, other.Key, false, other.Email)
}
