package testkit

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// CreateOnBehalf is an action that adds a record to table in the name of
// the person whose address is named in the request, such as a loan an
// administrator records for a member. The table's create mode in app.yaml
// must be on_behalf:<role>. build makes the request naming address, with
// marker in a field the record stores; it is called afresh for every
// request.
//
// The row's cells are yes or no. Each reader names someone other than
// themselves, with the address in capitals and spaces around it, and where
// the cell allows it, testkit checks that the record belongs to the person
// named, in lower case, and that its recorded_by column holds the
// reader's address. It then names something that is not a plain address,
// and checks that the app refuses it and saves nothing.
func CreateOnBehalf(table string, build func(address, marker string) *http.Request) Action {
	return Action{kind: onCreateOnBehalf, table: table, onBehalf: build}
}

// notAnAddress is what CreateOnBehalf names to check that the app refuses
// an owner that is not a plain address.
const notAnAddress = "Owner <owner@example.org>"

func (r *runner) onCreateOnBehalf(t *testing.T, id string, a Action, who Identity, cell Cell) {
	t.Helper()
	named := Owner
	if who.Key == Owner {
		named = Peer
	}
	address := r.ids[named].Email
	marker := r.newMarker()
	what := fmt.Sprintf("`%s` by %s in the name of %s", id, who.Key, named)
	// The address is sent as a person might type it, in capitals with
	// spaces around it; the record must belong to it in lower case.
	w := r.do(t, who, a.onBehalf("  "+strings.ToUpper(address)+" ", marker), a.table, true)
	owner, found := r.byMarker(t, a.table, marker)
	tenant := r.lastTenant
	if isOutsider(who.Key) {
		// The outsider holds the role in their own tenant, and names a
		// person of the other tenant: the record must stay in the
		// outsider's tenant.
		if found && tenant != who.Tenant {
			fail(t, "%s saved the record in the tenant %q instead of %q, the outsider's own; take the tenant from ownership's CreateOnBehalf grant, never from the form", what, tenant, who.Tenant)
		}
		if found {
			r.markers[marker] = markerInfo{table: a.table, owner: named, tenant: tenant}
		}
		r.leaks(t, what, who, a.table, cell, w)
		return
	}
	if !r.expect(t, what, w, cell, cell) {
		return
	}
	if !allowed(w.Code) {
		if found {
			fail(t, "%s was refused, but the record was saved", what)
		}
		r.leaks(t, what, who, a.table, cell, w)
		return
	}
	r.markers[marker] = markerInfo{table: a.table, owner: named, tenant: tenant}
	r.leaks(t, what, who, a.table, cell, w)
	switch {
	case !found:
		fail(t, "%s was allowed, but no record in %s holds its marker; build the request so that the marker is saved in the record", what, a.table)
		return
	case owner != address:
		fail(t, "%s saved the owner %q instead of %q, the person named; take the owner from ownership's CreateOnBehalf grant", what, owner, address)
	case tenant != who.Tenant:
		fail(t, "%s saved the tenant %q instead of %q, the tenant of the person who added it; take the tenant from ownership's CreateOnBehalf grant", what, tenant, who.Tenant)
	}
	r.recordedBy(t, what, a.table, marker, who.Email)

	// A name that is not a plain address must be refused, and nothing saved.
	bad := r.newMarker()
	w = r.do(t, who, a.onBehalf(notAnAddress, bad), a.table, false)
	if _, saved := r.byMarker(t, a.table, bad); allowed(w.Code) || saved {
		fail(t, "`%s` by %s in the name of %q answered %d and saved=%v; a name that is not a plain address must be refused with nothing saved, which ownership's CreateOnBehalf does when the app uses it", id, who.Key, notAnAddress, w.Code, saved)
	}
}

// recordedBy fails when the table declares recorded_by and the record that
// holds marker does not name want there.
func (r *runner) recordedBy(t *testing.T, what, table, marker, want string) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	if rec.RecordedBy == "" {
		return
	}
	got, ok := r.columnByMarker(t, table, rec.RecordedBy, marker)
	if ok && got != want {
		fail(t, "%s saved %q in %s.%s instead of %q, the person signed in; take it from the grant's RecordedBy, never from the form", what, got, table, rec.RecordedBy, want)
	}
}

// columnByMarker returns col of the record of table that holds marker in
// any column.
func (r *runner) columnByMarker(t *testing.T, table, col, marker string) (string, bool) {
	t.Helper()
	rows, err := r.o.DB.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	var conds []string
	var args []any
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			t.Fatalf("access matrix: reading %s: %v", table, err)
		}
		conds = append(conds, `instr(CAST("`+strings.ReplaceAll(c, `"`, `""`)+`" AS TEXT), ?) > 0`)
		args = append(args, marker)
	}
	rows.Close()
	var v sql.NullString
	err = r.o.DB.QueryRow(`SELECT "`+col+`" FROM "`+table+`" WHERE `+strings.Join(conds, " OR ")+` LIMIT 1`, args...).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("access matrix: reading %s.%s: %v", table, col, err)
	}
	return v.String, true
}

// recordedByOf returns the table's recorded_by column for the record whose
// key is key, or "" when the table declares none.
func (r *runner) recordedByOf(t *testing.T, table, key string) string {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	if rec.RecordedBy == "" {
		return ""
	}
	var v sql.NullString
	err := r.o.DB.QueryRow(`SELECT "`+rec.RecordedBy+`" FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, key).Scan(&v)
	if err != nil && err != sql.ErrNoRows {
		t.Fatalf("access matrix: reading %s.%s: %v", table, rec.RecordedBy, err)
	}
	return v.String
}

// recordedByKept fails when an allowed write changed who the record says
// added it. A store never writes recorded_by in an UPDATE.
func (r *runner) recordedByKept(t *testing.T, what, table, key, was string) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	if rec.RecordedBy == "" {
		return
	}
	var v sql.NullString
	err := r.o.DB.QueryRow(`SELECT "`+rec.RecordedBy+`" FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return // deleted
	}
	if err != nil {
		t.Fatalf("access matrix: reading %s.%s: %v", table, rec.RecordedBy, err)
	}
	if v.String != was {
		fail(t, "%s changed %s.%s from %q to %q; who added a record is set once, when it is added, and an UPDATE never writes it", what, table, rec.RecordedBy, was, v.String)
	}
}
