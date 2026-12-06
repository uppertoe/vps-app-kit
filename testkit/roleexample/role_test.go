// Package roleexample is a small app with two privileged roles, moderators
// who read every article and editors who delete any, so its matrix heads a
// column for each instead of Administrator. It is a package of its own
// because Unrestricted's registry belongs to the program.
package roleexample_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

var everyArticle = ownership.Unrestricted("articles", "Only the test of a broken article page reads every article")

func get(path string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, path, nil)
	return r
}

func post(path string) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(""))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestRoleColumns(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE articles (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL)`); err != nil {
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
	holds := func(r *http.Request, role string) bool {
		id, _ := gateway.From(r.Context())
		return id.HasRole(role)
	}
	rt := router.New(router.Options{PublicOrigin: origin})
	rt.HandleFunc("GET /articles", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		sc, err := own.Visible(r.Context(), "articles")
		if bug == "editor-reads-all" && holds(r, "editor") {
			sc, err = everyArticle.Scope(), nil
		}
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := sc.Where("articles")
		rows, err := db.QueryContext(r.Context(), `SELECT body FROM articles WHERE `+cond+` ORDER BY id`, args...)
		if err != nil {
			failed(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var b string
			_ = rows.Scan(&b)
			fmt.Fprintln(w, b)
		}
	})
	rt.HandleFunc("GET /articles/{id}", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "articles", r.PathValue("id"), ownership.Read)
		if err != nil {
			failed(w, err)
			return
		}
		id, _ := g.Record("articles", ownership.Read)
		var b string
		if err := db.QueryRowContext(r.Context(), `SELECT body FROM articles WHERE id = ?`, id).Scan(&b); err != nil {
			failed(w, ownership.ErrNotFound)
			return
		}
		fmt.Fprint(w, b)
	})
	rt.HandleFunc("POST /articles/{id}/delete", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "articles", r.PathValue("id"), ownership.Edit)
		if bug == "moderator-deletes" && holds(r, "moderator") {
			g, err = everyArticle.Grant(r.PathValue("id"), ownership.Edit), nil
		}
		if err != nil {
			failed(w, err)
			return
		}
		id, _ := g.Record("articles", ownership.Edit)
		if _, err := db.ExecContext(r.Context(), `DELETE FROM articles WHERE id = ?`, id); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/articles", http.StatusSeeOther)
	})
	testkit.Run(t, "access-matrix.md", testkit.Options{
		Handler:  rt,
		Origin:   origin,
		Manifest: m,
		DB:       db,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			res, err := db.Exec(`INSERT INTO articles(author_email, body) VALUES (?, ?)`, owner.Email, "Article "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
	}, map[string]testkit.Action{
		"article.list":   testkit.List("articles", func() *http.Request { return get("/articles") }),
		"article.read":   testkit.OnRecord("articles", func(key string) *http.Request { return get("/articles/" + key) }),
		"article.delete": testkit.OnRecord("articles", func(key string) *http.Request { return post("/articles/" + key + "/delete") }),
	})
}

// Each mistake by one of the two roles must fail the matrix in that role's
// column.
func TestRoleMistakesAreCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistakes; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once per mistake")
	}
	for name, want := range map[string]string{
		"editor-reads-all":  "`article.list` by role:editor answered 200 with a record of",
		"moderator-deletes": "`article.delete` by role:moderator on owner's record was allowed",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestRoleColumns$", "-test.count=1")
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
