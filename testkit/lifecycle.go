package testkit

import (
	"context"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/ownership"
)

// Lifecycle checks that the app's tenancy can be expired cleanly. It seeds a
// record of every declared table, with a record of each child table under
// it, for a person in TenantA and for the administrator in TenantB, and one
// shared baseline row in every baseline table, through the app's own Seed
// and SeedUnder. It then expires TenantA with p.Expire and fails when any
// TenantA row remains in a declared table, or when any TenantB or baseline
// row has gone. It also fails when a table that app.yaml does not declare
// has a column named like a declared tenant column, since Expire would leave
// that table's rows behind.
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
	if _, err := p.Expire(context.Background(), TenantA); err != nil {
		t.Fatalf("lifecycle: Expire(%s): %v", TenantA, err)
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
