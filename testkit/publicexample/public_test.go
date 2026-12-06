// Package publicexample is a suggestion box whose form is public and whose
// list is for administrators, run with signed identity in enforce mode. A
// public route carries no identity, so testkit must not expect it to refuse
// a tampered assertion, while the gated list must still refuse one.
package publicexample_test

import (
	"context"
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

// bug names one deliberate mistake, set by the test that proves testkit
// catches it.
var bug = os.Getenv("TESTKIT_BUG")

func TestPublicForm(t *testing.T) {
	signer := testkit.SignedIdentity(t, "example")
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE suggestions (id INTEGER PRIMARY KEY, body TEXT NOT NULL)`); err != nil {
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
	if bug == "assertion-off" {
		// The app ignores the assertion, as before signed identity.
		t.Setenv("GATEWAY_ASSERTION", "off")
	}
	rt := router.New(router.Options{PublicOrigin: origin, App: "example"})
	rt.HandleFunc("POST /suggest", access.Public("anyone may send a suggestion"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Create(r.Context(), "suggestions")
		if err != nil {
			failed(w, err)
			return
		}
		if _, err := g.Owner("suggestions"); err != nil {
			failed(w, err)
			return
		}
		if _, err := db.ExecContext(r.Context(), `INSERT INTO suggestions(body) VALUES (?)`, r.FormValue("body")); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	rt.HandleFunc("GET /admin/suggestions", access.Role("admin"), func(w http.ResponseWriter, r *http.Request) {
		sc, err := own.Visible(r.Context(), "suggestions")
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := sc.Where("suggestions")
		rows, err := db.QueryContext(r.Context(), `SELECT body FROM suggestions WHERE `+cond, args...)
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
	rt.HandleFunc("GET /admin/suggestions/{id}", access.Role("admin"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "suggestions", r.PathValue("id"), ownership.Read)
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := g.Where("suggestions", ownership.Read)
		var b string
		if err := db.QueryRowContext(r.Context(), `SELECT body FROM suggestions WHERE `+cond, args...).Scan(&b); err != nil {
			failed(w, ownership.ErrNotFound)
			return
		}
		fmt.Fprint(w, b)
	})
	post := func(path string, v url.Values) *http.Request {
		r, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	matrix := "access-matrix.md"
	if bug == "own-cell" {
		// An own cell on a table with no owner column: no record is
		// anyone's own, so testkit refuses the matrix before it runs.
		b, _ := os.ReadFile(matrix)
		matrix = filepath.Join(t.TempDir(), "access-matrix.md")
		os.WriteFile(matrix, []byte(strings.Replace(string(b), "`suggestion.read` | no | no | yes", "`suggestion.read` | own | own | yes", 1)), 0o600)
	}
	testkit.Run(t, matrix, testkit.Options{
		Handler:  rt,
		Origin:   origin,
		Manifest: m,
		DB:       db,
		Signer:   signer,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			res, err := db.Exec(`INSERT INTO suggestions(body) VALUES (?)`, "Suggestion "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
	}, map[string]testkit.Action{
		"suggestion.add": testkit.Create("suggestions", func(marker string) *http.Request {
			return post("/suggest", url.Values{"body": {"Suggestion " + marker}})
		}),
		"suggestion.list": testkit.List("suggestions", func() *http.Request {
			r, _ := http.NewRequest(http.MethodGet, "/admin/suggestions", nil)
			return r
		}),
		"suggestion.read": testkit.OnRecord("suggestions", func(key string) *http.Request {
			r, _ := http.NewRequest(http.MethodGet, "/admin/suggestions/"+key, nil)
			return r
		}),
	})
}

// The gated list must still refuse a tampered assertion: an app that does
// not check the assertion fails the matrix.
func TestPublicFormMistakeIsCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistake; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once for the mistake")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPublicForm$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TESTKIT_BUG=assertion-off")
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "suggestion.list") || strings.Contains(string(out), "`suggestion.add` by owner with") {
		t.Fatalf("want a failure on the gated list only:\n%s", out)
	}
}

// An own cell on a table with no owner column is refused before the run,
// with a message that says to write yes or no.
func TestOwnCellWithoutAnOwnerColumn(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistake; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once for the mistake")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPublicForm$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TESTKIT_BUG=own-cell")
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "the owner cell of `suggestion.read` (access-matrix.md:7) says own, but suggestions has no owner column in app.yaml, so no record is anyone's own; write yes or no") {
		t.Fatalf("want the own cell refused:\n%s", out)
	}
}
