package testkit

// Reviewer's tests for CheckRoutes on a matrix with an Another tenant column
// (Gas #59), written from the design before the build: the column says
// nothing about route levels, so CheckRoutes ignores it, and it still
// catches a route opened to the wrong role.

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const tenantRoutesMatrix = `| Action | Route | Owner | Another person | Administrator | Another tenant | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|---|---|
| List requests ` + "`request.list`" + ` | ` + "`GET /requests`" + ` | own | own | yes | no | no | no | no |
| Confirm ` + "`request.confirm`" + ` | POST /requests/{id}/confirm | own | own | no | no | no | no | no |
| Report ` + "`request.report`" + ` | ` + "`GET  /admin/report`" + ` | no | no | yes | no | no | no | no |
`

const tenantRoutesGood = "GET    /requests            role user\nPOST   /requests/{id}/confirm role user\nGET    /admin/report        role admin\nGET /{$} public (the landing page)\n"

func tenantRoutesManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nroles:\n  - {name: admin, label: Administrator}\ntenancy:\n  label: Workspace\nrecords:\n  - {table: requests, label: Requests, owner: author_email, tenant: workspace, read: managed:admin, change: managed:admin}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func tenantMatrix(t *testing.T) *Matrix {
	t.Helper()
	m, err := ParseMatrix(tenantRoutesMatrix)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A matching app with the column passes, on both an untenanted and a
// tenanted manifest.
func TestCheckRoutesIgnoresAnotherTenant(t *testing.T) {
	m := tenantMatrix(t)
	for name, man := range map[string]*manifest.Manifest{"tenanted": tenantRoutesManifest(t), "untenanted": routesManifest(t)} {
		if p := CheckRoutes(m, man, tenantRoutesGood, RouteOptions{}); len(p) != 0 {
			t.Errorf("%s: a matching app with an Another tenant column: %v", name, p)
		}
	}
}

// The column never hides a wrong level: a route opened to the wrong role,
// or narrowed, or opened to visitors, is still caught, and no message
// blames the Another tenant column.
func TestCheckRoutesStillCatchesWrongLevelsWithAnotherTenant(t *testing.T) {
	m := tenantMatrix(t)
	man := tenantRoutesManifest(t)
	for _, c := range []struct {
		name, from, to, want string
	}{
		{"the report opened to every member", "/admin/report        role admin", "/admin/report        role user", "GET /admin/report is declared role user"},
		{"the report opened to everyone", "/admin/report        role admin", "/admin/report        public (oops)", "GET /admin/report is declared public"},
		{"the list behind the admin role", "/requests            role user", "/requests            role admin", "refuses Owner and Another person"},
		{"the confirm route missing", "POST   /requests/{id}/confirm role user\n", "", "declares no such route"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := strings.Replace(tenantRoutesGood, c.from, c.to, 1)
			p := CheckRoutes(m, man, bad, RouteOptions{})
			if len(p) != 1 || !strings.Contains(p[0], c.want) {
				t.Fatalf("want one problem saying %q, got %v", c.want, p)
			}
			if strings.Contains(strings.ToLower(p[0]), "another tenant") || strings.Contains(p[0], Outsider) {
				t.Errorf("the problem names the Another tenant column: %s", p[0])
			}
		})
	}
	// The suggestion for the opened report is still the admin role.
	bad := strings.Replace(tenantRoutesGood, "/admin/report        role admin", "/admin/report        role user", 1)
	if p := CheckRoutes(m, man, bad, RouteOptions{}); len(p) != 1 || !strings.Contains(p[0], "declare it role admin") {
		t.Errorf("the opened report's suggestion: %v", p)
	}
}

// The parser still refuses an Another tenant cell other than no, so the
// column CheckRoutes ignores can never claim a route reaches another
// tenant.
func TestAnotherTenantCellsStillMustReadNo(t *testing.T) {
	for _, v := range []string{"yes", "own", "flagged", "own or flagged", "**yes**"} {
		src := strings.Replace(tenantRoutesMatrix, "| own | own | yes | no | no | no | no |", "| own | own | yes | "+v+" | no | no | no |", 1)
		if _, err := ParseMatrix(src); err == nil || !strings.Contains(err.Error(), "Another tenant") {
			t.Errorf("an Another tenant cell reading %q was accepted: %v", v, err)
		}
	}
}

// A matrix without the column checks exactly as before.
func TestCheckRoutesWithoutAnotherTenantUnchanged(t *testing.T) {
	m, err := ParseMatrix(routesMatrix)
	if err != nil {
		t.Fatal(err)
	}
	good := "GET    /requests            role user\nPOST   /requests/{id}/confirm role user\nGET    /admin/report        role admin\n"
	if p := CheckRoutes(m, routesManifest(t), good, RouteOptions{}); len(p) != 0 {
		t.Errorf("a matching app: %v", p)
	}
}
