package testkit

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/teams"
)

// Lifecycle checks that the app's teams can be expired cleanly. It seeds a
// record of every declared table, with a record of each child table under
// it, for a person in TeamA and for the administrator in TeamB, and one
// shared baseline row in every baseline table, through the app's own Seed
// and SeedUnder. It then expires TeamA with p.Expire and fails when any
// TeamA row remains in a declared table, or when any TeamB or baseline
// row has gone. It expires through the coordinator's handler (package
// teams), as the coordinator does. It also fails when a table that
// app.yaml does not declare has a column named like a declared team
// column, since Expire would leave that table's rows behind, or has a
// foreign key into a teamScoped table that cascades or sets NULL or a
// default, since Expire then refuses.
//
// For teams stored in rows, call it with the same Options as Run, after
// SignedIdentity.
func Lifecycle(t *testing.T, o Options, p *ownership.Policy) {
	t.Helper()
	if o.Manifest == nil || !o.Manifest.TeamScoped() || o.DB == nil || o.Seed == nil {
		t.Fatal("lifecycle: Options needs Manifest (with teams), DB and Seed")
	}
	if o.Manifest.TeamFiles() {
		t.Fatal("lifecycle: this fixture checks team columns in the app database; it cannot check expiry of team files")
	}
	r := &runner{o: o, ids: Identities(o.UserRoles, o.AdminRole, o.CardRole), markers: map[string]markerInfo{},
		parents: map[string]string{}, info: map[string]*markerInfo{}, foreign: map[string]string{}}
	r.ids[Outsider] = outsider(o)
	for k, id := range r.ids {
		if id.Named() && k != Outsider {
			id.Team, id.Tenant = TeamA, TeamA
			r.ids[k] = id
		}
	}
	r.seedBaselines(t)
	for _, rec := range o.Manifest.Records {
		if rec.IsChild() {
			continue
		}
		r.seed(t, rec.Table, Owner, false, "")
		r.seed(t, rec.Table, Outsider, false, "")
	}
	count := func(where string, args ...any) map[string]int64 {
		out := map[string]int64{}
		for _, rec := range o.Manifest.Records {
			var n int64
			if err := o.DB.QueryRow(`SELECT count(*) FROM "`+rec.Table+`" WHERE `+strings.ReplaceAll(where, "TEAM", `"`+rec.Team+`"`), args...).Scan(&n); err != nil {
				t.Fatalf("lifecycle: counting %s: %v", rec.Table, err)
			}
			out[rec.Table] = n
		}
		return out
	}
	otherBefore, baseBefore := count("TEAM = ?", TeamB), count("TEAM IS NULL")
	// Expire through the coordinator's handler, as the Front desk does.
	token := strings.Repeat("t", teams.MinToken)
	h, err := teams.Handler(p, teams.Options{Token: token})
	if err != nil {
		t.Fatalf("lifecycle: building the handler: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, teams.PathExpire, strings.NewReader("team="+TeamA))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("lifecycle: expiring %s answered %d: %s", TeamA, w.Code, w.Body.String())
	}
	for table, n := range count("TEAM = ?", TeamA) {
		if n != 0 {
			t.Errorf("lifecycle: %d of %s's records remain in %s after Expire", n, TeamA, table)
		}
	}
	otherAfter, baseAfter := count("TEAM = ?", TeamB), count("TEAM IS NULL")
	for table := range otherBefore {
		if otherAfter[table] != otherBefore[table] {
			t.Errorf("lifecycle: expiring %s removed %d of %s's records from %s", TeamA, otherBefore[table]-otherAfter[table], TeamB, table)
		}
		if baseAfter[table] != baseBefore[table] {
			t.Errorf("lifecycle: expiring %s removed %d baseline records from %s", TeamA, baseBefore[table]-baseAfter[table], table)
		}
	}
	declared, cols := map[string]bool{}, map[string]bool{}
	for _, rec := range o.Manifest.Records {
		declared[rec.Table] = true
		cols[rec.Team] = true
	}
	teamScoped := map[string]bool{}
	for _, rec := range o.Manifest.Records {
		teamScoped[rec.Table] = true
	}
	fks, err := o.DB.Query(`SELECT m.name, f."table", upper(f.on_delete) FROM sqlite_schema m JOIN pragma_foreign_key_list(m.name) f WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("lifecycle: reading the foreign keys: %v", err)
	}
	for fks.Next() {
		var table, target, onDelete string
		if err := fks.Scan(&table, &target, &onDelete); err != nil {
			t.Fatal(err)
		}
		if !declared[table] && teamScoped[target] && (onDelete == "CASCADE" || onDelete == "SET NULL" || onDelete == "SET DEFAULT") {
			t.Errorf("lifecycle: %s refers to %s with ON DELETE %s, but app.yaml does not declare it, so its rows carry no team and Expire refuses whenever one refers to the team's records; declare it under records with a team column", table, target, onDelete)
		}
	}
	fks.Close()
	rows, err := o.DB.Query(`SELECT m.name, c.name FROM sqlite_schema m JOIN pragma_table_info(m.name) c WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name NOT LIKE 'kit_%'`)
	if err != nil {
		t.Fatalf("lifecycle: reading the schema: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		if !declared[table] && cols[col] {
			t.Errorf("lifecycle: %s has a column %s, as the declared team columns do, but app.yaml does not declare it, so Expire leaves its rows behind; declare it under records", table, col)
		}
	}
}
