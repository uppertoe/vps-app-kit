package testkit_test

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

// bug names one deliberate mistake in the example app, set by the test that
// proves testkit catches it.
var bug = os.Getenv("TESTKIT_BUG")

type store struct{ db *sql.DB }

// The store's functions take a Grant or a Scope, as an app's should.
func (s store) drafts(ctx context.Context, sc ownership.Scope) ([]string, error) {
	cond, args, err := sc.Where("drafts")
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT body FROM drafts WHERE `+cond+` ORDER BY id DESC`, args...)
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

func (s store) draft(ctx context.Context, g ownership.Grant) (string, error) {
	id, err := g.Record("drafts", ownership.Read)
	if err != nil {
		return "", err
	}
	var b string
	err = s.db.QueryRowContext(ctx, `SELECT body FROM drafts WHERE id = ?`, id).Scan(&b)
	return b, err
}

func (s store) addDraft(ctx context.Context, g ownership.Grant, body string) error {
	owner, err := g.Owner("drafts")
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO drafts(author_email, body) VALUES (?, ?)`, owner, body)
	return err
}

func (s store) deleteDraft(ctx context.Context, g ownership.Grant) error {
	cond, args, err := g.Where("drafts", ownership.Edit)
	if err != nil {
		return err
	}
	return ownership.Changed(s.db.ExecContext(ctx, `DELETE FROM drafts WHERE `+cond, args...))
}

func (s store) notes(ctx context.Context, sc ownership.Scope) ([]string, error) {
	cond, args, err := sc.Where("notes")
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT body FROM notes WHERE `+cond, args...)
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

func (s store) deleteNote(ctx context.Context, g ownership.Grant) error {
	cond, args, err := g.Where("notes", ownership.Edit)
	if err != nil {
		return err
	}
	return ownership.Changed(s.db.ExecContext(ctx, `DELETE FROM notes WHERE `+cond, args...))
}

var everyonesDrafts = ownership.Unrestricted("drafts", "Only the test of a broken list reads everyone's drafts")

func app(t *testing.T) (http.Handler, *sql.DB, *manifest.Manifest, *testkit.Queries) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.db")
	queries := new(testkit.Queries)
	db, err := sqlitex.OpenWith(path, queries.Wrap)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE drafts (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);
		CREATE TABLE notes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load("testdata/app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	own, err := ownership.New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	st := store{db}
	notFound := func(w http.ResponseWriter) { http.Error(w, "There is no such page.", http.StatusNotFound) }
	failed := func(w http.ResponseWriter, err error) {
		if errors.Is(err, ownership.ErrNotFound) {
			notFound(w)
			return
		}
		http.Error(w, "failed", http.StatusInternalServerError)
	}
	opts := router.Options{PublicOrigin: origin, App: m.Name}
	if bug == "assertion-ignored" {
		// An app that does not check the assertion, whatever the
		// environment says, as one on an older kit would.
		opts.Assertion, _ = gateway.NewVerifier(gateway.VerifierOptions{})
	}
	rt := router.New(opts)
	rt.HandleFunc("GET /drafts", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		sc, err := own.Visible(r.Context(), "drafts")
		if bug == "list-unscoped" {
			sc, err = everyonesDrafts.Scope(), nil
		}
		if err != nil {
			failed(w, err)
			return
		}
		list, err := st.drafts(r.Context(), sc)
		if err != nil {
			failed(w, err)
			return
		}
		fmt.Fprint(w, strings.Join(list, "\n"))
	})
	rt.HandleFunc("POST /drafts", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Create(r.Context(), "drafts")
		if err != nil {
			failed(w, err)
			return
		}
		if bug == "create-forged-owner" && r.FormValue("author_email") != "" {
			g = everyonesDrafts.CreateFor(r.FormValue("author_email"))
		}
		if err := st.addDraft(r.Context(), g, r.FormValue("body")); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/drafts", http.StatusSeeOther)
	})
	rt.HandleFunc("GET /drafts/{id}", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "drafts", r.PathValue("id"), ownership.Read)
		switch bug {
		case "read-unchecked":
			g, err = everyonesDrafts.Grant(r.PathValue("id"), ownership.Read), nil
		case "forbidden":
			var n int
			_ = db.QueryRow(`SELECT count(*) FROM drafts WHERE id = ?`, r.PathValue("id")).Scan(&n)
			if err != nil && n > 0 {
				http.Error(w, "That draft is not yours.", http.StatusForbidden)
				return
			}
		}
		if err != nil {
			failed(w, err)
			return
		}
		body, err := st.draft(r.Context(), g)
		if errors.Is(err, sql.ErrNoRows) {
			err = ownership.ErrNotFound
		}
		if err != nil {
			failed(w, err)
			return
		}
		fmt.Fprint(w, body)
	})
	rt.HandleFunc("POST /drafts/{id}/delete", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "drafts", r.PathValue("id"), ownership.Edit)
		if bug == "delete-unchecked" {
			_ = st.deleteDraft(r.Context(), everyonesDrafts.Grant(r.PathValue("id"), ownership.Edit))
		}
		if err != nil {
			failed(w, err)
			return
		}
		if err := st.deleteDraft(r.Context(), g); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/drafts", http.StatusSeeOther)
	})
	rt.HandleFunc("GET /notes", access.UserOrNetwork(), func(w http.ResponseWriter, r *http.Request) {
		sc, err := own.Visible(r.Context(), "notes")
		if err != nil {
			failed(w, err)
			return
		}
		list, err := st.notes(r.Context(), sc)
		if err != nil {
			failed(w, err)
			return
		}
		if bug == "list-per-record" {
			// One more query for each note, as a list that looks up
			// something for every row would run.
			for range list {
				var n int
				_ = db.QueryRowContext(r.Context(), `SELECT count(*) FROM notes`).Scan(&n)
			}
		}
		fmt.Fprint(w, strings.Join(list, "\n"))
	})
	rt.HandleFunc("POST /notes/{id}/delete", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "notes", r.PathValue("id"), ownership.Edit)
		if err != nil {
			failed(w, err)
			return
		}
		if err := st.deleteNote(r.Context(), g); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/notes", http.StatusSeeOther)
	})
	return rt, db, m, queries
}

func form(path string, v url.Values) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func get(path string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, path, nil)
	return r
}

func TestExampleApp(t *testing.T) {
	// The example app runs with signed identity in enforce mode, as the
	// gateway's assertion reaches it on a server; the other examples run
	// on the identity headers alone.
	signer := testkit.SignedIdentity(t, "example")
	h, db, m, queries := app(t)
	actions := map[string]testkit.Action{
		"draft.list": testkit.List("drafts", func() *http.Request { return get("/drafts") }),
		"draft.create": testkit.Create("drafts", func(marker string) *http.Request {
			return form("/drafts", url.Values{"body": {"Draft " + marker}})
		}),
		"draft.read":   testkit.OnRecord("drafts", func(key string) *http.Request { return get("/drafts/" + key) }),
		"draft.delete": testkit.OnRecord("drafts", func(key string) *http.Request { return form("/drafts/"+key+"/delete", nil) }),
		"note.list":    testkit.List("notes", func() *http.Request { return get("/notes") }),
		"note.delete":  testkit.OnRecord("notes", func(key string) *http.Request { return form("/notes/"+key+"/delete", nil) }),
	}
	switch bug {
	case "action-extra":
		actions["draft.export"] = testkit.List("drafts", func() *http.Request { return get("/drafts") })
	case "row-missing":
		delete(actions, "note.delete")
	}
	testkit.Run(t, "testdata/access-matrix.md", testkit.Options{
		Handler:  h,
		Origin:   origin,
		Manifest: m,
		DB:       db,
		Queries:  queries,
		Signer:   signer,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			res, err := db.Exec(`INSERT INTO `+table+`(author_email, body) VALUES (?, ?)`, owner.Email, "Record "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
	}, actions)
}

// Each deliberate mistake in the example app must fail the matrix, with a
// message that names it.
func TestMistakesAreCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistakes; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once per mistake")
	}
	for name, want := range map[string]string{
		"read-unchecked":      "`draft.read` by peer on owner's record was allowed",
		"list-unscoped":       "`draft.list` by owner answered 200 with a record of peer's in drafts",
		"create-forged-owner": "saved the owner \"peer@example.org\" instead of \"owner@example.org\"",
		"forbidden":           "the matrix says own, so a record the reader may not reach must answer 404",
		"delete-unchecked":    "was refused, but the record changed",
		"action-extra":        "the Action `draft.export` has no row in access-matrix.md",
		"row-missing":         "the row `note.delete` (access-matrix.md:10) has no test",
		"list-per-record":     "query count: `note.list` by owner ran",
		"assertion-ignored":   "`draft.list` by owner with no signed identity assertion answered 200",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestExampleApp$", "-test.count=1")
			cmd.Env = append(os.Environ(), "TESTKIT_BUG="+name)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the matrix passed an app with the mistake %s", name)
			}
			prefix := "access matrix: "
			if strings.HasPrefix(want, "query count: ") {
				prefix = "query count: "
			}
			if !strings.Contains(string(out), prefix) || !strings.Contains(string(out), want) {
				t.Fatalf("the failure does not say %q:\n%s", want, out)
			}
		})
	}
}
