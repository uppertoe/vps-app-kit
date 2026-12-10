package testkit

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// TwoFilesOptions configures TwoFiles, the check for an app whose teams keep
// their records in files (teams.storage: files in app.yaml).
type TwoFilesOptions struct {
	// Handler is the app's router, built over a teamstore.Store whose files
	// are in a temporary directory, and over the policy from
	// ownership.NewWithStore.
	Handler http.Handler
	// Origin is the app's PUBLIC_URL, sent as the Origin of every write.
	Origin string
	// Signer is from SignedIdentity.
	Signer *Signer
	// Roles are the roles the person holds. Default user.
	Roles []string
	// Create makes one record in the person's team through the app's own
	// routes, so that the router creates the team's file as it would in
	// service, and returns a marker that the app shows for the record. It is
	// called once as TeamA and once as TeamB.
	Create func(t *testing.T, do func(*http.Request) *http.Response, team string) string
	// Routes are the paths of the app's GET routes that list or show
	// records, such as "/" and "/requests". Each is requested as each team.
	Routes []string
}

// TwoFiles puts a record in each of two real team files and fails when a
// route requested as one team shows the other team's record. Each team's
// records are in a file of their own, so a leak here means a route reached a
// file other than the one the router bound the request to: a second handle
// opened by the app, or a record carried between requests in memory.
func TwoFiles(t *testing.T, o TwoFilesOptions) {
	t.Helper()
	if o.Handler == nil || o.Origin == "" || o.Signer == nil || o.Create == nil || len(o.Routes) == 0 {
		t.Fatal("two files: Options needs Handler, Origin, Signer, Create and Routes")
	}
	roles := o.Roles
	if len(roles) == 0 {
		roles = []string{"user"}
	}
	as := func(team string) func(*http.Request) *http.Response {
		return func(r *http.Request) *http.Response {
			r.Header.Set("Origin", o.Origin)
			r.Header.Set(gateway.HeaderUser, "person@example.org")
			r.Header.Set(gateway.HeaderEmail, "person@example.org")
			r.Header.Set(gateway.HeaderRoles, strings.Join(roles, ","))
			r.Header.Set(gateway.HeaderTenant, team)
			o.Signer.Sign(r)
			w := httptest.NewRecorder()
			o.Handler.ServeHTTP(w, r)
			return w.Result()
		}
	}
	markers := map[string]string{}
	for _, team := range []string{TeamA, TeamB} {
		markers[team] = o.Create(t, as(team), team)
		if markers[team] == "" {
			t.Fatalf("two files: Create returned no marker for %s", team)
		}
	}
	if strings.Contains(markers[TeamA], markers[TeamB]) || strings.Contains(markers[TeamB], markers[TeamA]) {
		t.Fatal("two files: Create must return distinct markers that do not contain one another")
	}
	for _, team := range []string{TeamA, TeamB} {
		other := TeamB
		if team == TeamB {
			other = TeamA
		}
		sawOwn := false
		for _, route := range o.Routes {
			resp := as(team)(httptest.NewRequest("GET", route, nil))
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body := string(b)
			if strings.Contains(body, markers[other]) {
				fail(t, "two files: GET %s as %s shows %s's record %q", route, team, other, markers[other])
			}
			if strings.Contains(body, markers[team]) {
				sawOwn = true
			}
		}
		if !sawOwn {
			t.Errorf("two files: no route showed %s its own record %q, so the check proves nothing; list the route that shows it", team, markers[team])
		}
	}
}
