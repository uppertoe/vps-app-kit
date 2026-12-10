package testkit

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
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
	saved, found := r.saved(t, a.table, marker, "")
	owner, team := saved.owner, saved.team
	if who.Key == Outsider && r.inTeamFile(a.table) {
		cell = No
		if allowed(w.Code) {
			cell = Yes
		}
	} else if who.Key == Outsider {
		// The outsider holds the role in their own team, and names a
		// person of the other team: the record must stay in the
		// outsider's team.
		if found && team != who.Team {
			fail(t, "%s saved the record in the team %q instead of %q, the outsider's own; take the team from ownership's CreateOnBehalf grant, never from the form", what, team, who.Team)
		}
		if found {
			r.markers[marker] = markerInfo{table: a.table, owner: named, team: team}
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
	r.markers[marker] = markerInfo{table: a.table, owner: named, team: team}
	r.leaks(t, what, who, a.table, cell, w)
	switch {
	case !found:
		fail(t, "%s was allowed, but no record in %s holds its marker; build the request so that the marker is saved in the record", what, a.table)
		return
	case owner != address:
		fail(t, "%s saved the owner %q instead of %q, the person named; take the owner from ownership's CreateOnBehalf grant", what, owner, address)
	case team != who.Team:
		fail(t, "%s saved the team %q instead of %q, the team of the person who added it; take the team from ownership's CreateOnBehalf grant", what, team, who.Team)
	}
	rec, _ := r.o.Manifest.RecordFor(a.table)
	checkRecordedBy(t, what, rec, saved, who.Email)
	if r.inTeamFile(a.table) {
		r.tampered(t, what, who, a.table, func() *http.Request { return a.onBehalf(address, r.newMarker()) })
	}

	// A name that is not a plain address must be refused, and nothing saved.
	bad := r.newMarker()
	w = r.do(t, who, a.onBehalf(notAnAddress, bad), a.table, false)
	if _, saved := r.saved(t, a.table, bad, ""); allowed(w.Code) || saved {
		fail(t, "`%s` by %s in the name of %q answered %d and saved=%v; a name that is not a plain address must be refused with nothing saved, which ownership's CreateOnBehalf does when the app uses it", id, who.Key, notAnAddress, w.Code, saved)
	}
}

func checkRecordedBy(t *testing.T, what string, rec manifest.Record, saved savedRecord, want string) {
	t.Helper()
	if rec.RecordedBy != "" && saved.recordedBy != want {
		fail(t, "%s saved %q in %s.%s instead of %q, the person signed in; take it from the grant's RecordedBy, never from the form", what, saved.recordedBy, rec.Table, rec.RecordedBy, want)
	}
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
	err := r.scan(t, table, key, `SELECT "`+rec.RecordedBy+`" FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, []any{key}, []any{&v})
	if err != nil && err != sql.ErrNoRows {
		t.Fatalf("matrix fixture: reading %s.%s: %v", table, rec.RecordedBy, err)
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
	err := r.scan(t, table, key, `SELECT "`+rec.RecordedBy+`" FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, []any{key}, []any{&v})
	if err == sql.ErrNoRows {
		return // deleted
	}
	if err != nil {
		t.Fatalf("matrix fixture: reading %s.%s: %v", table, rec.RecordedBy, err)
	}
	if v.String != was {
		fail(t, "%s changed %s.%s from %q to %q; who added a record is set once, when it is added, and an UPDATE never writes it", what, table, rec.RecordedBy, was, v.String)
	}
}
