// Package filesexample is a small app whose teams keep their requests in a
// file each. It exercises testkit.Run and testkit.TwoFiles with the real router
// and ownership policy. It is a package of its own because the
// router's record of the team files belongs to the program.
package filesexample_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
	"github.com/uppertoe/vps-app-kit/testkit"
)

const origin = "https://example.example.org"

// build makes the app. When leaky, the list route remembers every request it
// has read in a package variable and shows them all, which is the mistake the
// check exists to catch.
func build(t *testing.T, leaky bool) testkit.Options {
	o, _ := buildWithPolicy(t, leaky, 0)
	return o
}

func buildWithPolicy(t *testing.T, leaky bool, openMax int) (testkit.Options, *ownership.Policy) {
	signer := testkit.SignedIdentity(t, "example")
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE categories (id TEXT PRIMARY KEY, body TEXT NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	st, err := teamstore.New(teamstore.Options{OpenMax: openMax, DataDir: t.TempDir(), Migrations: fstest.MapFS{
		"0001_requests.sql": {Data: []byte(`CREATE TABLE requests (id TEXT PRIMARY KEY, author_email TEXT NOT NULL, entered_by TEXT NOT NULL, body TEXT NOT NULL);
 CREATE TABLE comments (id TEXT PRIMARY KEY, request_id TEXT NOT NULL REFERENCES requests(id) ON DELETE CASCADE, body TEXT NOT NULL);`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m, err := manifest.Load("app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := ownership.NewWithStore(context.Background(), db, st, m)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var remembered []string
	verifier, err := gateway.VerifierFromEnv("example", nil)
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: origin, App: "example", Assertion: verifier})
	user := access.Role("user")
	add := func(w http.ResponseWriter, r *http.Request, g ownership.Grant, err error) {
		if err == nil {
			owner, _ := g.Owner("requests")
			recorder, _ := g.RecordedBy("requests")
			if os.Getenv("MATRIX_FILES_BUG") == "recorder" {
				recorder = owner
			}
			err = st.Tx(r.Context(), func(tx *sql.Tx) error {
				_, err := tx.Exec(`INSERT INTO requests(id, author_email, entered_by, body) VALUES (?, ?, ?, ?)`, teamstore.NewID(), owner, recorder, r.PostFormValue("body"))
				return err
			})
			if err == nil && os.Getenv("MATRIX_FILES_BUG") == "duplicate" {
				other := testkit.Identity{Team: testkit.TeamB, Email: "outsider@example.org"}
				err = st.Tx(other.Context(t.Context()), func(tx *sql.Tx) error {
					_, err := tx.Exec(`INSERT INTO requests VALUES (?, ?, ?, ?)`, teamstore.NewID(), owner, recorder, r.PostFormValue("body"))
					return err
				})
			}
		}
		respond(w, err)
	}
	rt.HandleFunc("POST /requests", user, func(w http.ResponseWriter, r *http.Request) {
		g, err := p.Create(r.Context(), "requests")
		add(w, r, g, err)
	})
	rt.HandleFunc("POST /admin/requests", access.Role("admin"), func(w http.ResponseWriter, r *http.Request) {
		g, err := p.CreateOnBehalf(r.Context(), "requests", r.PostFormValue("member"))
		add(w, r, g, err)
	})
	rt.HandleFunc("GET /requests", user, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		scope, err := p.Visible(ctx, "requests")
		if err != nil {
			respond(w, err)
			return
		}
		cond, args, err := scope.Where("requests")
		if err != nil {
			respond(w, err)
			return
		}
		var bodies []string
		err = st.Read(ctx, func(rd teamstore.Reader) error {
			var err error
			bodies, err = list(ctx, rd, `SELECT body FROM requests WHERE `+cond, args...)
			return err
		})
		if err != nil {
			respond(w, err)
			return
		}
		if leaky {
			mu.Lock()
			remembered = append(remembered, bodies...)
			bodies = append([]string(nil), remembered...)
			mu.Unlock()
		}
		categories, err := list(ctx, db, `SELECT body FROM categories`)
		if err != nil {
			respond(w, err)
			return
		}
		fmt.Fprint(w, strings.Join(append(bodies, categories...), "\n"))
	})
	// The page offers a link to each record the caller may open.
	for _, table := range []string{"requests", "comments"} {
		rt.HandleFunc("GET /"+table+"/{id}", user, func(w http.ResponseWriter, r *http.Request) {
			g, err := p.Check(r.Context(), table, r.PathValue("id"), ownership.Read)
			if err != nil {
				respond(w, err)
				return
			}
			key, err := g.Record(table, ownership.Read)
			if err != nil {
				respond(w, err)
				return
			}
			fmt.Fprintf(w, "%s %s", table, key)
		})
	}
	edit := func(statement string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			g, err := p.Check(ctx, "requests", r.PathValue("id"), ownership.Edit)
			if err != nil {
				respond(w, err)
				return
			}
			cond, args, err := g.Where("requests", ownership.Edit)
			if err == nil {
				err = st.Tx(ctx, func(tx *sql.Tx) error {
					return ownership.Changed(tx.Exec(statement+" WHERE "+cond, args...))
				})
			}
			respond(w, err)
		}
	}
	rt.HandleFunc("POST /requests/{id}/close", user, edit(`UPDATE requests SET body = 'closed'`))
	rt.HandleFunc("POST /requests/{id}/delete", user, edit(`DELETE FROM requests`))
	rt.HandleFunc("POST /requests/{id}/comments", user, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		g, err := p.CreateUnder(ctx, "comments", r.PathValue("id"))
		if err != nil {
			respond(w, err)
			return
		}
		cond, args, err := g.Under("comments")
		if err == nil {
			err = st.Tx(ctx, func(tx *sql.Tx) error {
				return ownership.Changed(tx.Exec(`INSERT INTO comments(id, request_id, body) SELECT ?, id, ? FROM requests WHERE `+cond,
					append([]any{teamstore.NewID(), r.PostFormValue("body")}, args...)...))
			})
		}
		respond(w, err)
	})
	rt.HandleFunc("GET /categories", user, func(w http.ResponseWriter, r *http.Request) {
		bodies, err := list(r.Context(), db, `SELECT body FROM categories`)
		if err != nil {
			respond(w, err)
			return
		}
		fmt.Fprint(w, strings.Join(bodies, "\n"))
	})
	rt.HandleFunc("POST /categories", user, func(w http.ResponseWriter, r *http.Request) {
		_, err := p.Create(r.Context(), "categories")
		if err == nil {
			_, err = db.Exec(`INSERT INTO categories VALUES (?, ?)`, teamstore.NewID(), r.PostFormValue("body"))
		}
		respond(w, err)
	})
	return testkit.Options{Handler: rt, Origin: origin, Signer: signer, DB: db, TeamStore: st, Manifest: m}, p
}

func run(t *testing.T, leaky bool) {
	o := build(t, leaky)
	testkit.TwoFiles(t, testkit.TwoFilesOptions{
		Handler: o.Handler, Origin: origin, Signer: o.Signer, Roles: []string{"user", "admin"},
		Create: func(t *testing.T, do func(*http.Request) *http.Response, team string) string {
			marker := "record-of-" + team
			if os.Getenv("MATRIX_FILES_BUG") == "overlap" {
				marker = "item-1"
				if team == testkit.TeamB {
					marker = "item-10"
				}
			}
			r, _ := http.NewRequest(http.MethodPost, "/requests", strings.NewReader(url.Values{"body": {marker}, "kit_team": {team}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp := do(r)
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 300 {
				t.Fatalf("creating as %s: %d %s", team, resp.StatusCode, b)
			}
			if team == testkit.TeamA {
				req := form("/categories", "shared-category")
				req.Header.Set(router.BindHeader, team)
				resp := do(req)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("creating the shared category answered %d", resp.StatusCode)
				}
			} else {
				req, _ := http.NewRequest("GET", "/requests", nil)
				resp := do(req)
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || !strings.Contains(string(body), "shared-category") {
					t.Fatalf("the second team did not see the shared category: %v, %s", err, body)
				}
			}
			return marker
		},
		Routes: []string{"/requests"},
	})
}

func TestTwoFilesPassesACorrectApp(t *testing.T) { run(t, false) }

func TestTwoFilesCatchesALeak(t *testing.T) {
	testkit.SkipInMutationRun(t)
	if os.Getenv("FILESEXAMPLE_LEAK") == "1" {
		run(t, true)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTwoFilesCatchesALeak$", "-test.count=1")
	cmd.Env = append(os.Environ(), "FILESEXAMPLE_LEAK=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "access matrix: two files: GET /requests as tenant-b shows tenant-a's record") {
		t.Fatalf("the leaking app was not caught (%v):\n%s", err, out)
	}
}

func respond(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
	case errors.Is(err, ownership.ErrNotAnAddress):
		http.Error(w, "Enter a member's email address", http.StatusUnprocessableEntity)
	case errors.Is(err, ownership.ErrNotFound):
		http.Error(w, "No such record", http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func list(ctx context.Context, rd teamstore.Reader, query string, args ...any) ([]string, error) {
	rows, err := rd.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		out = append(out, body)
	}
	return out, rows.Err()
}
