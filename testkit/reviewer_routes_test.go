package testkit_test

// Reviewer tests for the matrix's Route column and testkit.CheckRoutes,
// written from DESIGN.md (guard 2) without reading the implementation.

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/testkit"
)

const routeHeader = "| Action | Route | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |\n" +
	"|---|---|---|---|---|---|---|---|\n"

func reviewerManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nroles:\n" +
		"  - {name: admin, label: Administrator}\n" +
		"  - {name: moderator, label: Moderator}\n" +
		"  - {name: boss, label: Boss}\n" +
		"  - {name: night, label: Night desk, card: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func parse(t *testing.T, src string) *testkit.Matrix {
	t.Helper()
	m, err := testkit.ParseMatrix(src)
	if err != nil {
		t.Fatalf("ParseMatrix: %v\n%s", err, src)
	}
	return m
}

func check(t *testing.T, src, routes string, o testkit.RouteOptions) []string {
	t.Helper()
	return testkit.CheckRoutes(parse(t, src), reviewerManifest(t), routes, o)
}

// mention reports whether one problem holds every substring.
func mention(problems []string, subs ...string) bool {
	for _, p := range problems {
		ok := true
		for _, s := range subs {
			if !strings.Contains(strings.ToLower(p), strings.ToLower(s)) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

const reportRow = "| Run the report `request.report` | `GET /admin/report` | no | no | yes | no | no | no |\n"

// Comparison rule 4 (rb-01): an admin-only route declared role user is too
// open, and the problem names the route, the declared level, the row and the
// tighter level role admin.
func TestReviewerRB01TooOpen(t *testing.T) {
	p := check(t, routeHeader+reportRow, "GET /admin/report role user\n", testkit.RouteOptions{})
	if len(p) == 0 {
		t.Fatal("an admin-only route declared role user drew no problem")
	}
	if !mention(p, "GET /admin/report", "role user", "role admin") {
		t.Errorf("no problem names the route, the declared level and role admin: %q", p)
	}
	if !mention(p, "request.report") {
		t.Errorf("no problem names the row id: %q", p)
	}
	if !mention(p, "owner") {
		t.Errorf("no problem names the Owner column as wrongly admitted: %q", p)
	}
}

// Comparison rule 4 (rb-01): the same route declared role admin draws no problem.
func TestReviewerRB01Admin(t *testing.T) {
	if p := check(t, routeHeader+reportRow, "GET /admin/report role admin\n", testkit.RouteOptions{}); len(p) != 0 {
		t.Errorf("role admin drew problems: %q", p)
	}
}

// Comparison rule 4, confirm example: no level admits Owner and Another
// person without the administrator, so role user is not too open, even with
// extra roles and a card role in app.yaml.
func TestReviewerConfirmPasses(t *testing.T) {
	src := routeHeader + "| Confirm `request.confirm` | `POST /requests/{id}/confirm` | own | own | no | no | no | no |\n"
	if p := check(t, src, "POST /requests/{id}/confirm role user\n", testkit.RouteOptions{}); len(p) != 0 {
		t.Errorf("the confirm route drew problems: %q", p)
	}
}

// Comparison rule 3: Owner yes but the route declared role admin is too narrow.
func TestReviewerTooNarrowAdmin(t *testing.T) {
	src := routeHeader + "| List notes `note.list` | `GET /notes` | yes | yes | yes | no | no | no |\n"
	p := check(t, src, "GET /notes role admin\n", testkit.RouteOptions{})
	if !mention(p, "GET /notes", "role admin") {
		t.Errorf("too narrow was not reported: %q", p)
	}
}

// Comparison rule 3: own and flagged cells are not "no", so they also make a route too narrow.
func TestReviewerTooNarrowOwn(t *testing.T) {
	src := routeHeader + "| Confirm `request.confirm` | `POST /requests/{id}/confirm` | own | flagged | yes | no | no | no |\n"
	if p := check(t, src, "POST /requests/{id}/confirm role admin\n", testkit.RouteOptions{}); !mention(p, "POST /requests/{id}/confirm") {
		t.Errorf("own and flagged cells refused by role admin drew no problem: %q", p)
	}
}

// Comparison rule 3: Not signed in yes declared role user is too narrow.
func TestReviewerTooNarrowAnonymous(t *testing.T) {
	src := routeHeader + "| Home `home.view` | `GET /` | yes | yes | yes | yes | yes | yes |\n"
	if p := check(t, src, "GET / role user\n", testkit.RouteOptions{}); !mention(p, "GET /", "role user") {
		t.Errorf("a route open to visitors declared role user drew no problem: %q", p)
	}
}

// Comparison rule 4: a public route that the matrix refuses only to visitors is too open.
func TestReviewerPublicTooOpen(t *testing.T) {
	src := routeHeader + "| Board `board.view` | `GET /board` | yes | yes | yes | no | yes | yes |\n"
	p := check(t, src, "GET /board public (the board)\n", testkit.RouteOptions{})
	if !mention(p, "GET /board", "public") {
		t.Fatalf("a public route refused to visitors drew no problem: %q", p)
	}
	if !mention(p, "role user or network") && !mention(p, "card role night") {
		t.Errorf("the problem names no tighter level: %q", p)
	}
}

// Comparison rules 3 and 4: a public or webhook route the matrix opens to everyone draws no problem.
func TestReviewerOpenToEveryone(t *testing.T) {
	src := routeHeader +
		"| Home `home.view` | `GET /` | yes | yes | yes | yes | yes | yes |\n" +
		"| Hook `hook.receive` | `POST /hooks/stripe` | yes | yes | yes | yes | yes | yes |\n"
	if p := check(t, src, "GET / public (the landing page)\nPOST /hooks/stripe webhook (payment events)\n", testkit.RouteOptions{}); len(p) != 0 {
		t.Errorf("open routes drew problems: %q", p)
	}
}

// Comparison rule 2: a route the matrix names that the routes table does not declare exactly.
func TestReviewerRouteMissing(t *testing.T) {
	for _, tc := range []struct{ cell, routes, name string }{
		{"`GET /notes`", "GET /notes/{id} role user\n", "GET /notes"},
		{"`POST /notes`", "GET /notes role user\n", "POST /notes"},
		{"`GET /notes/{id}`", "GET /notes/{note} role user\n", "GET /notes/{id}"},
		{"`GET /admin/report`", "GET /admin/report superuser\n", "GET /admin/report"},
	} {
		src := routeHeader + "| Read `note.read` | " + tc.cell + " | yes | yes | yes | no | no | no |\n"
		if p := check(t, src, tc.routes, testkit.RouteOptions{}); !mention(p, tc.name) {
			t.Errorf("%s against %q drew no problem naming it: %q", tc.cell, tc.routes, p)
		}
	}
}

// Comparison rule 1: a row with no Route (from a table without the column) names no route.
func TestReviewerRowWithoutRoute(t *testing.T) {
	src := routeHeader + reportRow + "\n" +
		"| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |\n" +
		"|---|---|---|---|---|---|---|\n" +
		"| Export `draft.export` | no | no | yes | no | no | no |\n"
	p := check(t, src, "GET /admin/report role admin\n", testkit.RouteOptions{})
	if !mention(p, "draft.export", "names no route") {
		t.Errorf("a row with no route drew no problem: %q", p)
	}
}

// Comparison rules 3 and 4: rows sharing one route are taken together.
func TestReviewerSharedRoute(t *testing.T) {
	src := routeHeader +
		"| Any report `report.view` | `GET /reports/{id}` | no | no | yes | no | no | no |\n" +
		"| My report `report.mine` | `GET /reports/{id}` | own | own | no | no | no | no |\n"
	if p := check(t, src, "GET /reports/{id} role user\n", testkit.RouteOptions{}); len(p) != 0 {
		t.Errorf("taken together the rows admit Owner, Another person and the administrator, yet role user drew problems: %q", p)
	}
	if p := check(t, src, "GET /reports/{id} role admin\n", testkit.RouteOptions{}); !mention(p, "GET /reports/{id}") {
		t.Errorf("role admin refuses the owner that report.mine allows, yet drew no problem: %q", p)
	}
}

// Identities per column: a role column is resolved as Run resolves it.
func TestReviewerRoleColumn(t *testing.T) {
	src := "| Action | Owner | Another person | Moderator | Not signed in | Network | Break-glass card | Route |\n" +
		"|---|---|---|---|---|---|---|---|\n" +
		"| Review `queue.review` | no | no | yes | no | no | no | `GET /queue` |\n"
	p := check(t, src, "GET /queue role user\n", testkit.RouteOptions{})
	if !mention(p, "GET /queue", "role user", "role moderator") {
		t.Errorf("role user over a moderator-only route did not point to role moderator: %q", p)
	}
	if p := check(t, src, "GET /queue role moderator\n", testkit.RouteOptions{}); len(p) != 0 {
		t.Errorf("role moderator drew problems: %q", p)
	}
}

// Identities per column: a card role column is a card holding that role.
func TestReviewerCardRoleColumn(t *testing.T) {
	src := "| Action | Owner | Another person | Moderator | Not signed in | Network | Break-glass card | Night desk | Route |\n" +
		"|---|---|---|---|---|---|---|---|---|\n" +
		"| Board `desk.board` | yes | yes | yes | no | yes | yes | yes | `GET /desk` |\n"
	if p := check(t, src, "GET /desk card role night\n", testkit.RouteOptions{}); len(p) != 0 {
		t.Errorf("card role night drew problems: %q", p)
	}
	if p := check(t, src, "GET /desk role user\n", testkit.RouteOptions{}); !mention(p, "GET /desk", "role user") {
		t.Errorf("role user refuses the network and both cards, yet drew no problem: %q", p)
	}
}

// RouteOptions: UserRoles are the roles Owner and Another person hold.
func TestReviewerUserRolesOption(t *testing.T) {
	src := routeHeader + "| Moderate `post.moderate` | `POST /posts/{id}/hide` | yes | yes | yes | no | no | no |\n"
	routes := "POST /posts/{id}/hide role moderator\n"
	if p := check(t, src, routes, testkit.RouteOptions{UserRoles: []string{"user", "moderator"}}); len(p) != 0 {
		t.Errorf("Owner holds moderator under UserRoles, yet drew problems: %q", p)
	}
	if p := check(t, src, routes, testkit.RouteOptions{}); !mention(p, "POST /posts/{id}/hide") {
		t.Errorf("by default Owner holds only user, so role moderator is too narrow: %q", p)
	}
}

// RouteOptions: AdminRole is the role Administrator holds besides.
func TestReviewerAdminRoleOption(t *testing.T) {
	o := testkit.RouteOptions{AdminRole: "boss"}
	if p := check(t, routeHeader+reportRow, "GET /admin/report role boss\n", o); len(p) != 0 {
		t.Errorf("role boss with AdminRole boss drew problems: %q", p)
	}
	if p := check(t, routeHeader+reportRow, "GET /admin/report role admin\n", o); !mention(p, "GET /admin/report") {
		t.Errorf("with AdminRole boss the administrator lacks admin, yet role admin drew no problem: %q", p)
	}
}

// Routes table: blank lines and a trailing newline are not routes.
func TestReviewerRoutesTableBlankLines(t *testing.T) {
	routes := "\nGET /health public (health check)\n\nGET /admin/report role admin\n\n"
	if p := check(t, routeHeader+reportRow, routes, testkit.RouteOptions{}); len(p) != 0 {
		t.Errorf("blank lines in the routes table drew problems: %q", p)
	}
}

// Route column: backticks and surrounding space are removed and inner whitespace collapsed.
func TestReviewerRouteCellForms(t *testing.T) {
	for _, cell := range []string{
		"`GET /admin/report`",
		"GET /admin/report",
		"  `GET   /admin/report`  ",
		"` GET /admin/report `",
		"GET\t/admin/report",
	} {
		src := routeHeader + "| Run the report `request.report` | " + cell + " | no | no | yes | no | no | no |\n"
		m, err := testkit.ParseMatrix(src)
		if err != nil {
			t.Errorf("%q: %v", cell, err)
			continue
		}
		if got := m.Rows[0].Route; got != "GET /admin/report" {
			t.Errorf("%q: Route %q", cell, got)
		}
	}
}

// Route column: the header is case-insensitive, may sit in any column after
// the first, and is never read as a role column.
func TestReviewerRouteHeaderPosition(t *testing.T) {
	ids := "| Owner | Another person | Administrator | Not signed in | Network | Break-glass card |"
	cells := "| no | no | yes | no | no | no |"
	for _, tc := range []struct{ header, row string }{
		{"| Action | Route " + ids, "| Report `request.report` | `GET /admin/report` " + cells},
		{"| Action " + ids + " route |", "| Report `request.report` " + cells + " `GET /admin/report` |"},
		{"| Action | Owner | ROUTE | Another person | Administrator | Not signed in | Network | Break-glass card |",
			"| Report `request.report` | no | `GET /admin/report` | no | yes | no | no | no |"},
	} {
		n := strings.Count(tc.header, "|") - 1
		sep := "|" + strings.Repeat("---|", n)
		m, err := testkit.ParseMatrix(tc.header + "\n" + sep + "\n" + tc.row + "\n")
		if err != nil {
			t.Errorf("%s: %v", tc.header, err)
			continue
		}
		r := m.Rows[0]
		if r.Route != "GET /admin/report" {
			t.Errorf("%s: Route %q", tc.header, r.Route)
		}
		for _, c := range r.Columns {
			if strings.Contains(strings.ToLower(c), "route") {
				t.Errorf("%s: Route was read as a column %q", tc.header, c)
			}
		}
		for k := range r.Cells {
			if strings.Contains(strings.ToLower(k), "route") {
				t.Errorf("%s: Route was read as a cell %q", tc.header, k)
			}
		}
		if len(r.Columns) != 6 || r.Cells[testkit.Admin] != testkit.Yes || r.Cells[testkit.Owner] != testkit.No {
			t.Errorf("%s: columns %v, cells %v", tc.header, r.Columns, r.Cells)
		}
	}
}

// Route column: a matrix without one parses as before and its rows have Route "".
func TestReviewerNoRouteColumn(t *testing.T) {
	src := "| Action | Owner | Another person | Administrator | Not signed in | Network | Break-glass card |\n" +
		"|---|---|---|---|---|---|---|\n" +
		"| Open a draft `draft.read` | own | own | own | no | no | no |\n"
	m := parse(t, src)
	r := m.Rows[0]
	if r.Route != "" || r.ID != "draft.read" || len(r.Columns) != 6 || r.Cells[testkit.Owner] != testkit.Own {
		t.Errorf("%+v", r)
	}
}

// Route column: a cell that is not METHOD then a path starting with "/" is a parse error.
func TestReviewerMalformedRoute(t *testing.T) {
	for _, cell := range []string{
		"`/admin/report`",
		"`GET admin/report`",
		"`GET`",
		"yes",
		"`GET report /admin`",
	} {
		src := routeHeader + "| Run the report `request.report` | " + cell + " | no | no | yes | no | no | no |\n"
		if _, err := testkit.ParseMatrix(src); err == nil {
			t.Errorf("the Route cell %s parsed", cell)
		}
	}
}
