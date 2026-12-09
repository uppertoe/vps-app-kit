// target: internal/c1reviewer/routing (package routing_test)
//
// A record added through the router is stored in the team of the signed
// claim, whatever team the request names in a form field, a query
// string, a cookie or a header.
package routing_test

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/ownership"
)

func TestForgedTeamsNeverDecideWhereARecordIsStored(t *testing.T) {
	p, db := enableTeams(t)
	k := signedid.Generate()
	rt := newRouter(t, gateway.AssertionEnforce, k, nil)
	rt.HandleFunc("POST /requests", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := p.Create(r.Context(), "requests")
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		owner, err1 := g.Owner("requests")
		tn, err2 := g.Team("requests")
		if err := errors.Join(err1, err2); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res, err := db.Exec(`INSERT INTO requests(author_email, team, body) VALUES (?, ?, ?)`, owner, tn, r.FormValue("body"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		id, _ := res.LastInsertId()
		fmt.Fprint(w, id)
	})
	forged := url.Values{"body": {"x"}, "team": {"beta"}, "workspace": {"beta"}, "tenant": {"beta"}, "Tenant": {"beta"}, "team_id": {"beta"}}
	path := "/requests?team=beta&workspace=beta&tenant=beta"
	r := httptest.NewRequest("POST", path, strings.NewReader(forged.Encode()))
	r.Header = signed(k, "POST", path, ann, "user", `"alpha"`).Header.Clone()
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", origin)
	r.Header.Add(gateway.HeaderTenant, "beta")
	r.Header.Set("X-Team", "beta")
	r.Header.Set("X-Tenant", "beta")
	r.Header.Set("X-Workspace", "beta")
	r.AddCookie(&http.Cookie{Name: "team", Value: "beta"})
	r.AddCookie(&http.Cookie{Name: "tenant", Value: "beta"})
	r.AddCookie(&http.Cookie{Name: "workspace", Value: "beta"})
	w := serve(rt, r)
	if w.Code != 200 {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	var got sql.NullString
	if err := db.QueryRow(`SELECT team FROM requests WHERE id = ?`, strings.TrimSpace(w.Body.String())).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !got.Valid || got.String != "alpha" {
		t.Errorf("the record was stored in %+v, want alpha", got)
	}
}

// A signed-in person whose assertion carries no team cannot add a record
// to a team-scoped table, however the request names one.
func TestNoClaimNoRecordWhateverTheRequestSays(t *testing.T) {
	p, _ := enableTeams(t)
	k := signedid.Generate()
	rt := newRouter(t, gateway.AssertionEnforce, k, nil)
	rt.HandleFunc("GET /can-add", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := p.Create(r.Context(), "requests")
		if err == nil {
			tn, _ := g.Team("requests")
			fmt.Fprint(w, "granted:"+tn)
			return
		}
		fmt.Fprint(w, "refused")
	})
	r := signed(k, "GET", "/can-add?team=alpha&team=alpha", ann, "user", "")
	r.Header.Set(gateway.HeaderTenant, "alpha")
	r.AddCookie(&http.Cookie{Name: "team", Value: "alpha"})
	w := serve(rt, r)
	if w.Code == 200 && w.Body.String() != "refused" {
		t.Errorf("a person with no team claim got %q", w.Body.String())
	}
	_ = ownership.ErrNoTeam
}
