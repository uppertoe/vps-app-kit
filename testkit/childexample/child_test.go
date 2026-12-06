// Package childexample is a small app whose requests carry comments and
// internal notes, declared as child tables. It proves that testkit checks
// child records under foreign parents, a row that needs its records in a
// given state, and that kitmutate's end-to-end run switches off a child's
// link to its parent. It is a package of its own because Unrestricted's
// registry belongs to the program.
package childexample_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/testkit"
)

const origin = "https://example.example.org"

// bug names one deliberate mistake in the app, set by the test that proves
// testkit catches it.
var bug = os.Getenv("TESTKIT_BUG")

var everyonesNotes = ownership.Unrestricted("notes", "Only the test of a broken request page reads every note")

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
CREATE TABLE requests (id INTEGER PRIMARY KEY, requester_email TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'open', body TEXT NOT NULL);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id), body TEXT NOT NULL);
CREATE TABLE notes (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id), body TEXT NOT NULL);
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

// bodies lists the body of every row a query returns.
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

// children lists the records of a child table under one request, within
// the scope.
func (a *app) children(ctx context.Context, table string, sc ownership.Scope, request any) ([]string, error) {
	cond, args, err := sc.WhereAs(table, "c")
	if err != nil {
		return nil, err
	}
	return a.bodies(ctx, `SELECT c.body FROM `+table+` c WHERE `+cond+` AND c.request_id = ? ORDER BY c.id`, append(args, request)...)
}

func (a *app) show(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	g, err := a.own.Check(ctx, "requests", r.PathValue("id"), ownership.Read)
	if err != nil {
		a.failed(w, err)
		return
	}
	id, _ := g.Record("requests", ownership.Read)
	page, err := a.bodies(ctx, `SELECT body FROM requests WHERE id = ?`, id)
	if err != nil {
		a.failed(w, err)
		return
	}
	for _, table := range []string{"comments", "notes"} {
		sc, err := a.own.Visible(ctx, table)
		if table == "notes" && bug == "notes-to-members" {
			sc, err = everyonesNotes.Scope(), nil
		}
		if err != nil {
			a.failed(w, err)
			return
		}
		more, err := a.children(ctx, table, sc, id)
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
	cond, args, err := sc.Where("requests")
	if err != nil {
		a.failed(w, err)
		return
	}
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
	if _, err := a.db.ExecContext(r.Context(), `INSERT INTO requests(requester_email, body) VALUES (?, ?)`, owner, r.FormValue("body")); err != nil {
		a.failed(w, err)
		return
	}
	http.Redirect(w, r, "/requests", http.StatusSeeOther)
}

// addUnder adds a comment or a note under the request in the path.
func (a *app) addUnder(table string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if table == "comments" && bug == "comment-any-parent" {
			if _, err := a.db.ExecContext(ctx, `INSERT INTO comments(request_id, body) SELECT id, ? FROM requests WHERE id = ?`, r.FormValue("body"), r.PathValue("id")); err != nil {
				a.failed(w, err)
				return
			}
			http.Redirect(w, r, "/requests", http.StatusSeeOther)
			return
		}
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
		if bug == "comment-forged-parent" && r.FormValue("request_id") != "" {
			_, err = a.db.ExecContext(ctx, `INSERT INTO `+table+`(request_id, body) VALUES (?, ?)`, r.FormValue("request_id"), r.FormValue("body"))
		} else {
			err = ownership.Changed(a.db.ExecContext(ctx, `INSERT INTO `+table+`(request_id, body) SELECT requests.id, ? FROM requests WHERE `+under,
				append([]any{r.FormValue("body")}, args...)...))
		}
		if err != nil {
			a.failed(w, err)
			return
		}
		http.Redirect(w, r, "/requests/"+r.PathValue("id"), http.StatusSeeOther)
	}
}

func (a *app) deleteComment(w http.ResponseWriter, r *http.Request) {
	g, err := a.own.Check(r.Context(), "comments", r.PathValue("id"), ownership.Edit)
	if err != nil {
		a.failed(w, err)
		return
	}
	cond, args, err := g.Where("comments", ownership.Edit)
	if err == nil {
		err = ownership.Changed(a.db.ExecContext(r.Context(), `DELETE FROM comments WHERE `+cond, args...))
	}
	if err != nil {
		a.failed(w, err)
		return
	}
	http.Redirect(w, r, "/requests", http.StatusSeeOther)
}

// confirm closes a resolved request. Only the person who sent it may: an
// administrator may change every request, but confirms only their own.
func (a *app) confirm(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	g, err := a.own.Check(ctx, "requests", r.PathValue("id"), ownership.Edit)
	if err != nil {
		a.failed(w, err)
		return
	}
	id, _ := g.Record("requests", ownership.Read)
	_ = id
	who, _ := gateway.From(ctx)
	cond, args, err := g.Where("requests", ownership.Edit)
	if err != nil {
		a.failed(w, err)
		return
	}
	var requester, status string
	if err := a.db.QueryRowContext(ctx, `SELECT requester_email, status FROM requests WHERE `+cond, args...).Scan(&requester, &status); err != nil {
		a.failed(w, ownership.ErrNotFound)
		return
	}
	if requester != who.Email && bug != "confirm-by-admin" {
		a.failed(w, ownership.ErrNotFound)
		return
	}
	if status != "resolved" {
		http.Error(w, "The request has not been resolved yet.", http.StatusConflict)
		return
	}
	if err := ownership.Changed(a.db.ExecContext(ctx, `UPDATE requests SET status = 'closed' WHERE `+cond+` AND status = 'resolved'`, args...)); err != nil {
		a.failed(w, err)
		return
	}
	http.Redirect(w, r, "/requests/"+r.PathValue("id"), http.StatusSeeOther)
}

func requestApp(t *testing.T) (*app, http.Handler, *manifest.Manifest) {
	t.Helper()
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
	own, err := ownership.New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, own: own}
	rt := router.New(router.Options{PublicOrigin: origin})
	user := access.Role("user")
	rt.HandleFunc("GET /requests", user, a.list)
	rt.HandleFunc("POST /requests", user, a.add)
	rt.HandleFunc("GET /requests/{id}", user, a.show)
	rt.HandleFunc("POST /requests/{id}/confirm", user, a.confirm)
	rt.HandleFunc("POST /requests/{id}/comments", user, a.addUnder("comments"))
	rt.HandleFunc("POST /requests/{id}/notes", user, a.addUnder("notes"))
	rt.HandleFunc("POST /comments/{id}/delete", user, a.deleteComment)
	return a, rt, m
}

func TestChildApp(t *testing.T) {
	a, h, m := requestApp(t)
	confirm := testkit.OnRecord("requests", func(key string) *http.Request { return form("/requests/"+key+"/confirm", nil) })
	if bug != "confirm-no-state" {
		confirm = confirm.In("resolved")
	}
	testkit.Run(t, "access-matrix.md", testkit.Options{
		Handler:  h,
		Origin:   origin,
		Manifest: m,
		DB:       a.db,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			res, err := a.db.Exec(`INSERT INTO requests(requester_email, body) VALUES (?, ?)`, owner.Email, "Request "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
		SeedUnder: func(t *testing.T, table, parentKey string, owner testkit.Identity, marker string) string {
			res, err := a.db.Exec(`INSERT INTO `+table+`(request_id, body) VALUES (?, ?)`, parentKey, table+" "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
		State: func(t *testing.T, table, key string, owner testkit.Identity, state string) {
			if _, err := a.db.Exec(`UPDATE requests SET status = ? WHERE id = ?`, state, key); err != nil {
				t.Fatal(err)
			}
		},
	}, map[string]testkit.Action{
		"request.list":    testkit.List("requests", func() *http.Request { return get("/requests") }),
		"request.read":    testkit.OnRecord("requests", func(key string) *http.Request { return get("/requests/" + key) }),
		"request.create":  testkit.Create("requests", func(marker string) *http.Request { return form("/requests", url.Values{"body": {marker}}) }),
		"request.confirm": confirm,
		"comment.create": testkit.CreateUnder("comments", func(parent, marker string) *http.Request {
			return form("/requests/"+parent+"/comments", url.Values{"body": {marker}})
		}),
		"comment.delete": testkit.OnRecord("comments", func(key string) *http.Request { return form("/comments/"+key+"/delete", nil) }),
		"note.create": testkit.CreateUnder("notes", func(parent, marker string) *http.Request {
			return form("/requests/"+parent+"/notes", url.Values{"body": {marker}})
		}),
	})
}

// Each mistake with a child table, or with a row's state, must fail the
// matrix.
func TestChildMistakesAreCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistakes; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once per mistake")
	}
	for name, want := range map[string]string{
		"notes-to-members":      "`request.read` by owner on their own record answered 200 with a record of owner's in notes",
		"comment-any-parent":    "`comment.create` by owner under peer's record was allowed",
		"comment-forged-parent": "saved the record under another requests record",
		"confirm-by-admin":      "`request.confirm` by admin on owner's record was allowed",
		"confirm-no-state":      "`request.confirm` by owner on their own record answered 409",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestChildApp$", "-test.count=1")
			cmd.Env = append(os.Environ(), "TESTKIT_BUG="+name)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the matrix passed an app with the mistake %s", name)
			}
			if !strings.Contains(string(out), "access matrix: ") || !strings.Contains(string(out), want) {
				t.Fatalf("the failure does not say %q:\n%s", want, out)
			}
		})
	}
}
