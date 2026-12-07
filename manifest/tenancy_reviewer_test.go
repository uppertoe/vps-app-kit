// target: manifest (package manifest_test)
//
// Reviewer tests for C1: manifest.Parse refuses every declaration that
// would leave a table outside the tenant condition.
package manifest_test

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const rvHead = `name: tenantdemo
title: Tenant demo
subdomain: tenantdemo
data_class: personal
roles:
  - name: admin
    label: Administrator
`

const rvTenancy = `tenancy:
  label: Workspace
`

const rvRequests = `  - table: requests
    label: Requests
    owner: author_email
    tenant: workspace
    read: managed:admin
    change: managed:admin
`

func rvParse(body string) (*manifest.Manifest, error) {
	return manifest.Parse([]byte(rvHead + body))
}

func TestTenancyParsesAndReportsTenanted(t *testing.T) {
	m, err := rvParse(rvTenancy + "records:\n" + rvRequests)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Tenanted() || m.Tenancy.Label != "Workspace" {
		t.Fatalf("Tenanted %v, Tenancy %+v", m.Tenanted(), m.Tenancy)
	}
	if r, _ := m.RecordFor("requests"); r.Tenant != "workspace" {
		t.Errorf("tenant column %q", r.Tenant)
	}
	plain, err := rvParse("records:\n" + strings.ReplaceAll(rvRequests, "    tenant: workspace\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Tenanted() {
		t.Error("a manifest without tenancy reports Tenanted")
	}
}

func TestTenancyRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		body string
	}{
		{"a table without a tenant column under tenancy",
			rvTenancy + "records:\n" + rvRequests + `  - table: notes
    label: Notes
    owner: author_email
    read: private
    change: private
`},
		{"a child table without its own tenant column",
			rvTenancy + "records:\n" + rvRequests + `  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
`},
		{"a tenant column without tenancy",
			"records:\n" + rvRequests},
		{"a baseline without tenancy",
			"records:\n" + `  - table: resources
    label: Resources
    baseline: true
    read: public
    change: role:admin
    reason: Shared resources
`},
		{"tenancy with an empty label",
			"tenancy:\n  label: \"\"\nrecords:\n" + rvRequests},
		{"tenancy with no label",
			"tenancy: {}\nrecords:\n" + rvRequests},
		{"a tenant column that is not a plain SQLite name",
			rvTenancy + "records:\n" + strings.Replace(rvRequests, "tenant: workspace", `tenant: "workspace; DROP TABLE requests"`, 1)},
		{"a tenant column that is the owner column",
			rvTenancy + "records:\n" + strings.Replace(rvRequests, "tenant: workspace", "tenant: author_email", 1)},
		{"a tenant column that is the id",
			rvTenancy + "records:\n" + strings.Replace(rvRequests, "tenant: workspace", "tenant: id", 1)},
		{"a tenant column that is the read flag",
			rvTenancy + "records:\n" + `  - table: recipes
    label: Recipes
    owner: author_email
    tenant: shared
    read: private
    change: private
    read_flag: shared
    reason: Shared recipes
`},
		{"a tenant column that is the parent column",
			rvTenancy + "records:\n" + rvRequests + `  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
    tenant: request_id
`},
		{"a tenant column that is recorded_by",
			rvTenancy + "records:\n" + `  - table: loans
    label: Loans
    owner: borrower_email
    tenant: lent_by
    read: managed:admin
    change: role:admin
    create: on_behalf:admin
    recorded_by: lent_by
`},
	} {
		if _, err := rvParse(c.body); err == nil {
			t.Errorf("Parse accepted %s", c.name)
		}
	}
}

// A misspelt key must not quietly turn tenancy off: an unknown top-level
// key such as "tenancies:" or a record key "tennant:" is refused, so the
// app is not left believing it is confined.
func TestMisspeltTenancyKeysAreRefused(t *testing.T) {
	for name, body := range map[string]string{
		"tenancies":   "tenancies:\n  label: Workspace\nrecords:\n" + strings.ReplaceAll(rvRequests, "    tenant: workspace\n", ""),
		"tennant":     rvTenancy + "records:\n" + strings.Replace(rvRequests, "tenant: workspace", "tennant: workspace", 1),
		"base_line":   rvTenancy + "records:\n" + rvRequests + "    base_line: true\n",
		"Tenant case": rvTenancy + "records:\n" + strings.Replace(rvRequests, "tenant: workspace", "Tenant: workspace", 1),
	} {
		if _, err := rvParse(body); err == nil {
			t.Errorf("Parse accepted the misspelling %s", name)
		}
	}
}
