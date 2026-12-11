package routing_test

import (
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// The same person and record key in two teams reach two independent files.
func TestSignedTeamSelectsTheRequestFile(t *testing.T) {
	p, store := enableTeams(t)
	key := signedid.Generate()
	rt := newRouter(t, gateway.AssertionEnforce, key, nil)
	rt.HandleFunc("POST /requests", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		g, err := p.Create(ctx, "requests")
		if err != nil {
			t.Fatal(err)
		}
		owner, err := g.Owner("requests")
		if err != nil {
			t.Fatal(err)
		}
		err = store.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO requests(id,author_email,body) VALUES(1,?,?)`, owner, r.FormValue("body"))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
	})
	rt.HandleFunc("GET /requests/1", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		err := store.Read(ctx, func(rd teamstore.Reader) error {
			var body string
			err := rd.QueryRowContext(ctx, `SELECT body FROM requests WHERE id=1`).Scan(&body)
			if err == nil {
				_, err = w.Write([]byte(body))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	teams := []string{"alpha", "beta"}
	for _, team := range teams {
		r := signed(key, "POST", "/requests", ann, "user", `"`+team+`"`)
		form := url.Values{"kit_team": {team}, "body": {"body-" + team}}
		r.Body = io.NopCloser(strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		if w := serve(rt, r); w.Code != http.StatusCreated {
			t.Fatalf("%s create: %d", team, w.Code)
		}
	}
	for _, team := range teams {
		r := signed(key, "GET", "/requests/1", ann, "user", `"`+team+`"`)
		if w := serve(rt, r); w.Code != http.StatusOK || w.Body.String() != "body-"+team {
			t.Fatalf("%s read: %d %q", team, w.Code, w.Body.String())
		}
	}
}
