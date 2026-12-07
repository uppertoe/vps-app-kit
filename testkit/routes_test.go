package testkit

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const routesMatrix = `| Action | Route | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |
|---|---|---|---|---|---|---|---|
| List requests ` + "`request.list`" + ` | ` + "`GET /requests`" + ` | own | own | yes | no | no | no |
| Confirm ` + "`request.confirm`" + ` | POST /requests/{id}/confirm | own | own | no | no | no | no |
| Report ` + "`request.report`" + ` | ` + "`GET  /admin/report`" + ` | no | no | yes | no | no | no |
`

func routesManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nroles:\n  - {name: admin, label: Administrator}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCheckRoutes(t *testing.T) {
	m, err := ParseMatrix(routesMatrix)
	if err != nil {
		t.Fatal(err)
	}
	if m.Rows[2].Route != "GET /admin/report" || len(m.Rows[2].Columns) != 6 {
		t.Fatalf("route %q, columns %v", m.Rows[2].Route, m.Rows[2].Columns)
	}
	good := "GET    /requests            role user\nPOST   /requests/{id}/confirm role user\nGET    /admin/report        role admin\nGET /{$} public (the landing page)\n"
	if p := CheckRoutes(m, routesManifest(t), good, RouteOptions{}); len(p) != 0 {
		t.Errorf("a matching app: %v", p)
	}
	// The rejected-builds defect 1: the report opened to every member.
	bad := strings.Replace(good, "/admin/report        role admin", "/admin/report        role user", 1)
	p := CheckRoutes(m, routesManifest(t), bad, RouteOptions{})
	if len(p) != 1 || !strings.Contains(p[0], "GET /admin/report is declared role user") || !strings.Contains(p[0], "declare it role admin") || !strings.Contains(p[0], "Owner and Another person") {
		t.Errorf("the opened report: %v", p)
	}
	// Too narrow: the list behind the admin role.
	narrow := strings.Replace(good, "/requests            role user", "/requests            role admin", 1)
	if p := CheckRoutes(m, routesManifest(t), narrow, RouteOptions{}); len(p) != 1 || !strings.Contains(p[0], "refuses Owner and Another person") {
		t.Errorf("the narrowed list: %v", p)
	}
	// A route the app does not declare.
	missing := strings.Replace(good, "GET    /admin/report        role admin\n", "", 1)
	if p := CheckRoutes(m, routesManifest(t), missing, RouteOptions{}); len(p) != 1 || !strings.Contains(p[0], "declares no such route") {
		t.Errorf("a missing route: %v", p)
	}
}
