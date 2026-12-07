package testkit

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/tenancy"
)

// Lifecycle checks that the app's tenancy can be expired cleanly. It seeds a
// record of every declared table, with a record of each child table under
// it, for a person in TenantA and for the administrator in TenantB, and one
// shared baseline row in every baseline table, through the app's own Seed
// and SeedUnder. It then expires TenantA with p.Expire and fails when any
// TenantA row remains in a declared table, or when any TenantB or baseline
// row has gone. It expires through the coordinator's handler (package
// tenancy), as the coordinator does. It also fails when a table that
// app.yaml does not declare has a column named like a declared tenant
// column, since Expire would leave that table's rows behind, or has a
// foreign key into a tenanted table that cascades or sets NULL or a
// default, since Expire then refuses.
//
// Call it from the app's tests with the same Options as Run, after
// SignedIdentity.
func Lifecycle(t *testing.T, o Options, p *ownership.Policy) {
	t.Helper()
	if o.Manifest == nil || !o.Manifest.Tenanted() || o.DB == nil || o.Seed == nil {
		t.Fatal("lifecycle: Options needs Manifest (with tenancy), DB and Seed")
	}
	r := &runner{o: o, ids: Identities(o.UserRoles, o.AdminRole, o.CardRole), markers: map[string]markerInfo{},
		parents: map[string]string{}, info: map[string]*markerInfo{}, foreign: map[string]string{}}
	r.ids[Outsider] = outsider(o)
	for k, id := range r.ids {
		if id.Named() && k != Outsider {
			id.Tenant = TenantA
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
			if err := o.DB.QueryRow(`SELECT count(*) FROM "`+rec.Table+`" WHERE `+strings.ReplaceAll(where, "TENANT", `"`+rec.Tenant+`"`), args...).Scan(&n); err != nil {
				t.Fatalf("lifecycle: counting %s: %v", rec.Table, err)
			}
			out[rec.Table] = n
		}
		return out
	}
	otherBefore, baseBefore := count("TENANT = ?", TenantB), count("TENANT IS NULL")
	// Expire through the coordinator's handler, as the Front desk does.
	token := strings.Repeat("t", tenancy.MinToken)
	h, err := tenancy.Handler(p, tenancy.Options{Token: token})
	if err != nil {
		t.Fatalf("lifecycle: building the handler: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, tenancy.PathExpire, strings.NewReader("tenant="+TenantA))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("lifecycle: expiring %s answered %d: %s", TenantA, w.Code, w.Body.String())
	}
	for table, n := range count("TENANT = ?", TenantA) {
		if n != 0 {
			t.Errorf("lifecycle: %d of %s's records remain in %s after Expire", n, TenantA, table)
		}
	}
	otherAfter, baseAfter := count("TENANT = ?", TenantB), count("TENANT IS NULL")
	for table := range otherBefore {
		if otherAfter[table] != otherBefore[table] {
			t.Errorf("lifecycle: expiring %s removed %d of %s's records from %s", TenantA, otherBefore[table]-otherAfter[table], TenantB, table)
		}
		if baseAfter[table] != baseBefore[table] {
			t.Errorf("lifecycle: expiring %s removed %d baseline records from %s", TenantA, baseBefore[table]-baseAfter[table], table)
		}
	}
	declared, cols := map[string]bool{}, map[string]bool{}
	for _, rec := range o.Manifest.Records {
		declared[rec.Table] = true
		cols[rec.Tenant] = true
	}
	tenanted := map[string]bool{}
	for _, rec := range o.Manifest.Records {
		tenanted[rec.Table] = true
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
		if !declared[table] && tenanted[target] && (onDelete == "CASCADE" || onDelete == "SET NULL" || onDelete == "SET DEFAULT") {
			t.Errorf("lifecycle: %s refers to %s with ON DELETE %s, but app.yaml does not declare it, so its rows carry no tenant and Expire refuses whenever one refers to the tenant's records; declare it under records with a tenant column", table, target, onDelete)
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
			t.Errorf("lifecycle: %s has a column %s, as the declared tenant columns do, but app.yaml does not declare it, so Expire leaves its rows behind; declare it under records", table, col)
		}
	}
}
