// Package flagexample is a small app whose recipes are private until their
// author shares one. It proves that testkit checks a table with a read flag,
// and kitmutate's end-to-end run switches its checks off. It is a package of
// its own because Unrestricted's registry belongs to the program.
package flagexample_test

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

func form(path string, v url.Values) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func get(path string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, path, nil)
	return r
}

var everyonesRecipes = ownership.Unrestricted("recipes", "Only the test of a broken recipe page reads every recipe")

// recipeApp is a small app whose recipes are private until their author
// shares one, after which everyone who may open the page reads it.
func recipeApp(t *testing.T) (http.Handler, *sql.DB, *manifest.Manifest) {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE recipes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, shared INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL)`); err != nil {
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
	failed := func(w http.ResponseWriter, err error) {
		if errors.Is(err, ownership.ErrNotFound) {
			http.Error(w, "There is no such page.", http.StatusNotFound)
			return
		}
		http.Error(w, "failed", http.StatusInternalServerError)
	}
	edit := func(stmt string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			g, err := own.Check(r.Context(), "recipes", r.PathValue("id"), ownership.Edit)
			if bug == "flag-grants-edit" {
				if rg, rerr := own.Check(r.Context(), "recipes", r.PathValue("id"), ownership.Read); rerr == nil {
					id, _ := rg.Record("recipes", ownership.Read)
					g, err = everyonesRecipes.Grant(id, ownership.Edit), nil
				}
			}
			if err != nil {
				failed(w, err)
				return
			}
			id, err := g.Record("recipes", ownership.Edit)
			if err == nil {
				_, err = db.ExecContext(r.Context(), stmt, id)
			}
			if err != nil {
				failed(w, err)
				return
			}
			http.Redirect(w, r, "/recipes", http.StatusSeeOther)
		}
	}
	rt := router.New(router.Options{PublicOrigin: origin})
	rt.HandleFunc("GET /recipes", access.UserOrNetwork(), func(w http.ResponseWriter, r *http.Request) {
		sc, err := own.Visible(r.Context(), "recipes")
		if bug == "flag-list-all" {
			sc, err = everyonesRecipes.Scope(), nil
		}
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, err := sc.Where("recipes")
		if err != nil {
			failed(w, err)
			return
		}
		rows, err := db.QueryContext(r.Context(), `SELECT body FROM recipes WHERE `+cond+` ORDER BY id`, args...)
		if err != nil {
			failed(w, err)
			return
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var b string
			_ = rows.Scan(&b)
			out = append(out, b)
		}
		fmt.Fprint(w, strings.Join(out, "\n"))
	})
	rt.HandleFunc("GET /recipes/{id}", access.UserOrNetwork(), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "recipes", r.PathValue("id"), ownership.Read)
		if bug == "flag-read-unflagged" && errors.Is(err, ownership.ErrNotFound) {
			var n int
			_ = db.QueryRow(`SELECT count(*) FROM recipes WHERE id = ?`, r.PathValue("id")).Scan(&n)
			if n > 0 {
				g, err = everyonesRecipes.Grant(r.PathValue("id"), ownership.Read), nil
			}
		}
		if err != nil {
			failed(w, err)
			return
		}
		id, _ := g.Record("recipes", ownership.Read)
		var b string
		if err := db.QueryRowContext(r.Context(), `SELECT body FROM recipes WHERE id = ?`, id).Scan(&b); err != nil {
			failed(w, ownership.ErrNotFound)
			return
		}
		fmt.Fprint(w, b)
	})
	rt.HandleFunc("POST /recipes/{id}/share", access.Role("user"), edit(`UPDATE recipes SET shared = 1 WHERE id = ?`))
	rt.HandleFunc("POST /recipes/{id}/delete", access.Role("user"), edit(`DELETE FROM recipes WHERE id = ?`))
	return rt, db, m
}

func TestFlaggedApp(t *testing.T) {
	h, db, m := recipeApp(t)
	testkit.Run(t, "access-matrix.md", testkit.Options{
		Handler:  h,
		Origin:   origin,
		Manifest: m,
		DB:       db,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			res, err := db.Exec(`INSERT INTO recipes(author_email, body) VALUES (?, ?)`, owner.Email, "Recipe "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
	}, map[string]testkit.Action{
		"recipe.list":   testkit.List("recipes", func() *http.Request { return get("/recipes") }),
		"recipe.read":   testkit.OnRecord("recipes", func(key string) *http.Request { return get("/recipes/" + key) }),
		"recipe.share":  testkit.OnRecord("recipes", func(key string) *http.Request { return form("/recipes/"+key+"/share", nil) }),
		"recipe.delete": testkit.OnRecord("recipes", func(key string) *http.Request { return form("/recipes/"+key+"/delete", nil) }),
	})
}

// Each mistake with the read flag must fail the matrix.
func TestFlagMistakesAreCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistakes; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once per mistake")
	}
	for name, want := range map[string]string{
		"flag-list-all":       "`recipe.list` by owner answered 200 with a record of peer's in recipes",
		"flag-read-unflagged": "`recipe.read` by network on owner's record was allowed",
		"flag-grants-edit":    "`recipe.delete` by owner on peer's flagged record was allowed",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestFlaggedApp$", "-test.count=1")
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
