// Package parentexample is a small app whose requests carry comments and
// internal notes, kept apart for each workspace, and whose request page
// lists them through ownership.VisibleUnder, under the request its grant
// names. Its comments and notes have no page of their own that lists or
// opens them. It proves that kitmutate reports a child's check that the
// parent's grant covers as guarded by the parent, and that the same page
// built from Visible with its own "AND request_id = ?" is still MISSED,
// because nothing then proves that the parent confines the list. It is a
// package of its own because Unrestricted's registry belongs to the
// program.
package parentexample_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/device"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/testkit"
)

const origin = "https://example.example.org"

// bug names a variant of the app, set by kitmutate's end-to-end tests:
// plain-visible lists the children with Visible and the app's own
// "AND request_id = ?", as the recipe once did.
var bug = os.Getenv("TESTKIT_BUG")

func form(path string, v url.Values) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func get(path string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, path, nil)
	return r
}

const schema = `
CREATE TABLE requests (id INTEGER PRIMARY KEY, requester_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id), workspace TEXT, body TEXT NOT NULL);
CREATE TABLE notes (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id), workspace TEXT, body TEXT NOT NULL);
`

type app struct {
	db  *sql.DB
	own *ownership.Policy
}

func (a *app) failed(w http.ResponseWriter, err error) {
	if errors.Is(err, ownership.ErrNotFound) {
		http.Error(w, "There is no such page.", http.StatusNotFound)
		return
	}
	http.Error(w, "failed", http.StatusInternalServerError)
}

func (a *app) bodies(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// children lists a child table's records under the request g names.
func (a *app) children(ctx context.Context, table string, g ownership.Grant) ([]string, error) {
	if bug == "plain-visible" {
		sc, err := a.own.Visible(ctx, table)
		if err != nil {
			return nil, err
		}
		id, err := g.Record("requests", ownership.Read)
		if err != nil {
			return nil, err
		}
		cond, args, err := sc.Where(table)
		if err != nil {
			return nil, err
		}
		return a.bodies(ctx, `SELECT body FROM `+table+` WHERE `+cond+` AND request_id = ? ORDER BY id`, append(args, id)...)
	}
	sc, err := a.own.VisibleUnder(ctx, table, g)
	if err != nil {
		return nil, err
	}
	cond, args, err := sc.Where(table)
	if err != nil {
		return nil, err
	}
	return a.bodies(ctx, `SELECT body FROM `+table+` WHERE `+cond+` ORDER BY id`, args...)
}

func (a *app) show(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	g, err := a.own.Check(ctx, "requests", r.PathValue("id"), ownership.Read)
	if err != nil {
		a.failed(w, err)
		return
	}
	cond, args, _ := g.Where("requests", ownership.Read)
	page, err := a.bodies(ctx, `SELECT body FROM requests WHERE `+cond, args...)
	if err != nil {
		a.failed(w, err)
		return
	}
	for _, table := range []string{"comments", "notes"} {
		more, err := a.children(ctx, table, g)
		if err != nil {
			a.failed(w, err)
			return
		}
		page = append(page, more...)
	}
	fmt.Fprint(w, strings.Join(page, "\n"))
}

func (a *app) list(w http.ResponseWriter, r *http.Request) {
	sc, err := a.own.Visible(r.Context(), "requests")
	if err != nil {
		a.failed(w, err)
		return
	}
	cond, args, _ := sc.Where("requests")
	out, err := a.bodies(r.Context(), `SELECT body FROM requests WHERE `+cond+` ORDER BY id`, args...)
	if err != nil {
		a.failed(w, err)
		return
	}
	fmt.Fprint(w, strings.Join(out, "\n"))
}

func (a *app) add(w http.ResponseWriter, r *http.Request) {
	g, err := a.own.Create(r.Context(), "requests")
	if err != nil {
		a.failed(w, err)
		return
	}
	owner, _ := g.Owner("requests")
	tenant, err := g.Tenant("requests")
	if err != nil {
		a.failed(w, err)
		return
	}
	if _, err := a.db.ExecContext(r.Context(), `INSERT INTO requests(requester_email, workspace, body) VALUES (?, ?, ?)`, owner, tenant, r.FormValue("body")); err != nil {
		a.failed(w, err)
		return
	}
	http.Redirect(w, r, "/requests", http.StatusSeeOther)
}

func (a *app) addUnder(table string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		g, err := a.own.CreateUnder(ctx, table, r.PathValue("id"))
		if err != nil {
			a.failed(w, err)
			return
		}
		under, args, err := g.Under(table)
		if err != nil {
			a.failed(w, err)
			return
		}
		tenant, err := g.Tenant(table)
		if err != nil {
			a.failed(w, err)
			return
		}
		err = ownership.Changed(a.db.ExecContext(ctx, `INSERT INTO `+table+`(request_id, workspace, body) SELECT requests.id, ?, ? FROM requests WHERE `+under,
			append([]any{tenant, r.FormValue("body")}, args...)...))
		if err != nil {
			a.failed(w, err)
			return
		}
		http.Redirect(w, r, "/requests/"+r.PathValue("id"), http.StatusSeeOther)
	}
}

func TestParentApp(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load("app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	signer := testkit.SignedIdentity(t, "example")
	own, err := ownership.New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := gateway.VerifierFromEnv("example", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, own: own}
	// An app with workspaces gives the router its device Jar, which ends
	// the browser's cookies when the workspace changes.
	jar, err := device.NewJar("0123456789abcdef0123456789abcdef-example", origin)
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: origin, App: "example", Assertion: verifier, Jar: jar})
	user := access.Role("user")
	rt.HandleFunc("GET /requests", user, a.list)
	rt.HandleFunc("POST /requests", user, a.add)
	rt.HandleFunc("GET /requests/{id}", user, a.show)
	rt.HandleFunc("POST /requests/{id}/comments", user, a.addUnder("comments"))
	rt.HandleFunc("POST /requests/{id}/notes", user, a.addUnder("notes"))
	testkit.Run(t, "access-matrix.md", testkit.Options{
		Signer:   signer,
		Handler:  rt,
		Origin:   origin,
		Manifest: m,
		DB:       db,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			res, err := db.Exec(`INSERT INTO requests(requester_email, workspace, body) VALUES (?, ?, ?)`, owner.Email, owner.Tenant, "Request "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
		SeedUnder: func(t *testing.T, table, parentKey string, owner testkit.Identity, marker string) string {
			res, err := db.Exec(`INSERT INTO `+table+`(request_id, workspace, body) VALUES (?, ?, ?)`, parentKey, owner.Tenant, table+" "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
	}, map[string]testkit.Action{
		"request.list":   testkit.List("requests", func() *http.Request { return get("/requests") }),
		"request.read":   testkit.OnRecord("requests", func(key string) *http.Request { return get("/requests/" + key) }),
		"request.create": testkit.Create("requests", func(marker string) *http.Request { return form("/requests", url.Values{"body": {marker}}) }),
		"comment.create": testkit.CreateUnder("comments", func(parent, marker string) *http.Request {
			return form("/requests/"+parent+"/comments", url.Values{"body": {marker}})
		}),
		"note.create": testkit.CreateUnder("notes", func(parent, marker string) *http.Request {
			return form("/requests/"+parent+"/notes", url.Values{"body": {marker}})
		}),
	})
}
