// Package onbehalfexample is a small equipment register: administrators
// record loans for members, who see their own, and keep a list of
// categories that everyone sees. It is a package of its own because
// Unrestricted's registry belongs to the program.
package onbehalfexample_test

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

// anyLoan is the mistake the clean-room build made: an owner from the form,
// through Unrestricted, with nothing to say who may name one.
var anyLoan = ownership.Unrestricted("loans", "Only the test of a broken loan page adds loans for anyone")

func get(path string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, path, nil)
	return r
}

func post(path string, v url.Values) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestOnBehalf(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE categories (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, lent_by TEXT NOT NULL, item TEXT NOT NULL)`); err != nil {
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
		switch {
		case errors.Is(err, ownership.ErrNotFound):
			http.Error(w, "There is no such page.", http.StatusNotFound)
		case errors.Is(err, ownership.ErrNotAnAddress):
			http.Error(w, "Enter the member's email address.", http.StatusUnprocessableEntity)
		default:
			http.Error(w, "failed", http.StatusInternalServerError)
		}
	}
	// The store's functions, each taking the proof of its check.
	addCategory := func(ctx context.Context, g ownership.Grant, name string) (int64, error) {
		if _, err := g.Owner("categories"); err != nil {
			return 0, err
		}
		res, err := db.ExecContext(ctx, `INSERT INTO categories(name) VALUES (?)`, name)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	lend := func(ctx context.Context, g ownership.Grant, item string) (int64, error) {
		borrower, err := g.Owner("loans")
		if err != nil {
			return 0, err
		}
		by, err := g.RecordedBy("loans")
		if err != nil {
			return 0, err
		}
		res, err := db.ExecContext(ctx, `INSERT INTO loans(borrower_email, lent_by, item) VALUES (?, ?, ?)`, borrower, by, item)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	list := func(w http.ResponseWriter, r *http.Request, table, col string) {
		sc, err := own.Visible(r.Context(), table)
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := sc.Where(table)
		rows, err := db.QueryContext(r.Context(), `SELECT `+col+` FROM `+table+` WHERE `+cond+` ORDER BY id`, args...)
		if err != nil {
			failed(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			fmt.Fprintln(w, s)
		}
	}
	rt := router.New(router.Options{PublicOrigin: origin})
	rt.HandleFunc("GET /categories", access.Role("user"), func(w http.ResponseWriter, r *http.Request) { list(w, r, "categories", "name") })
	rt.HandleFunc("POST /categories", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Create(r.Context(), "categories")
		if err != nil {
			failed(w, err)
			return
		}
		if _, err := addCategory(r.Context(), g, r.FormValue("name")); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/categories", http.StatusSeeOther)
	})
	rt.HandleFunc("GET /loans", access.Role("user"), func(w http.ResponseWriter, r *http.Request) { list(w, r, "loans", "item") })
	// The route admits every member, so the role in on_behalf:admin is the
	// only check, and the mutation run can show that the matrix catches its
	// loss. A real app would also put the page under /admin/.
	rt.HandleFunc("POST /loans", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		named := r.FormValue("borrower_email")
		g, err := own.CreateOnBehalf(r.Context(), "loans", named)
		switch bug {
		case "owner-from-form":
			g, err = anyLoan.CreateFor(named), nil
		case "owner-is-the-admin":
			g, err = own.Create(r.Context(), "loans")
		}
		if err != nil {
			failed(w, err)
			return
		}
		item := r.FormValue("item")
		if bug == "owner-as-typed" {
			by, _ := g.RecordedBy("loans")
			_, err = db.ExecContext(r.Context(), `INSERT INTO loans(borrower_email, lent_by, item) VALUES (?, ?, ?)`, named, by, item)
		} else if bug == "recorded-by-from-form" {
			borrower, _ := g.Owner("loans")
			_, err = db.ExecContext(r.Context(), `INSERT INTO loans(borrower_email, lent_by, item) VALUES (?, ?, ?)`, borrower, r.FormValue("lent_by"), item)
		} else {
			_, err = lend(r.Context(), g, item)
		}
		if err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/loans", http.StatusSeeOther)
	})
	// Changing a loan changes its item, and never who recorded it.
	rt.HandleFunc("POST /loans/{id}/edit", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "loans", r.PathValue("id"), ownership.Edit)
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, err := g.Where("loans", ownership.Edit)
		if err != nil {
			failed(w, err)
			return
		}
		set, vals := `item = ?`, []any{r.FormValue("item")}
		if bug == "recorded-by-changed-on-edit" {
			who, _ := gateway.From(r.Context())
			set, vals = `item = ?, lent_by = ?`, append(vals, who.Email)
		}
		if err := ownership.Changed(db.ExecContext(r.Context(), `UPDATE loans SET `+set+` WHERE `+cond, append(vals, args...)...)); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/loans", http.StatusSeeOther)
	})
	testkit.Run(t, "access-matrix.md", testkit.Options{
		Handler:  rt,
		Origin:   origin,
		Manifest: m,
		DB:       db,
		// Both tables are seeded through the app's own store and checks.
		// testkit gives owner the Administrator role for them, because
		// only administrators add categories and loans.
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			ctx := owner.Context(context.Background())
			var id int64
			switch table {
			case "categories":
				g, err := own.Create(ctx, "categories")
				if err != nil {
					t.Fatal(err)
				}
				id, err = addCategory(ctx, g, "Category "+marker)
				if err != nil {
					t.Fatal(err)
				}
			case "loans":
				g, err := own.Create(ctx, "loans")
				if err != nil {
					t.Fatal(err)
				}
				id, err = lend(ctx, g, "Loan "+marker)
				if err != nil {
					t.Fatal(err)
				}
			}
			return fmt.Sprint(id)
		},
	}, map[string]testkit.Action{
		"category.list": testkit.List("categories", func() *http.Request { return get("/categories") }),
		"category.add": testkit.Create("categories", func(marker string) *http.Request {
			return post("/categories", url.Values{"name": {"Category " + marker}})
		}),
		"loan.list": testkit.List("loans", func() *http.Request { return get("/loans") }),
		"loan.edit": testkit.OnRecord("loans", func(key string) *http.Request {
			return post("/loans/"+key+"/edit", url.Values{"item": {"Changed"}})
		}),
		"loan.create": testkit.CreateOnBehalf("loans", func(address, marker string) *http.Request {
			return post("/loans", url.Values{"borrower_email": {address}, "item": {"Loan " + marker}})
		}),
	})
}

// Each mistake must fail the matrix.
func TestOnBehalfMistakesAreCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistakes; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once per mistake")
	}
	for name, want := range map[string]string{
		"owner-from-form":             "`loan.create` by owner in the name of peer was allowed",
		"owner-is-the-admin":          "saved the owner \"admin@example.org\" instead of \"owner@example.org\", the person named",
		"recorded-by-from-form":       "in loans.lent_by instead of \"admin@example.org\"",
		"owner-as-typed":              "saved the owner \"  OWNER@EXAMPLE.ORG \" instead of \"owner@example.org\"",
		"recorded-by-changed-on-edit": "`loan.edit` by admin on owner's record changed loans.lent_by from \"owner@example.org\" to \"admin@example.org\"",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestOnBehalf$", "-test.count=1")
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
