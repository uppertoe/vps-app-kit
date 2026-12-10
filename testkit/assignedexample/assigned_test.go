// Package assignedexample_test exercises assigned work and a sender's
// confirmation through signed requests and the standard matrix runner.
package assignedexample_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

const schema = `CREATE TABLE requests (
	id TEXT PRIMARY KEY, author_email TEXT NOT NULL, assignee_email TEXT,
	body TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'open'
);
CREATE INDEX assigned_requests ON requests(assignee_email);
CREATE TABLE comments (id TEXT PRIMARY KEY, request_id TEXT NOT NULL REFERENCES requests(id), body TEXT NOT NULL);`

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAssignedMatrix(t *testing.T) {
	const origin = "https://example.example.org"
	signer := testkit.SignedIdentity(t, "example")
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	st, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: fstest.MapFS{"0001_requests.sql": {Data: []byte(schema)}}})
	check(t, err)
	t.Cleanup(func() { st.Close() })
	m, err := manifest.Load("app.yaml")
	check(t, err)
	p, err := ownership.NewWithStore(t.Context(), db, st, m)
	check(t, err)
	verifier, err := gateway.VerifierFromEnv("example", nil)
	check(t, err)
	rt := router.New(router.Options{PublicOrigin: origin, App: "example", Assertion: verifier})
	handle := func(pattern string, h func(context.Context, http.ResponseWriter, *http.Request) error) {
		rt.HandleFunc(pattern, access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
			switch err := h(r.Context(), w, r); {
			case err == nil:
			case errors.Is(err, ownership.ErrNotFound), errors.Is(err, sql.ErrNoRows):
				http.Error(w, "No such record", http.StatusNotFound)
			default:
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		})
	}
	handle("GET /requests", func(ctx context.Context, w http.ResponseWriter, _ *http.Request) error {
		s, err := p.Visible(ctx, "requests")
		if err != nil {
			return err
		}
		where, args, err := s.WhereContext(ctx, "requests")
		if err != nil {
			return err
		}
		return st.Read(ctx, func(rd teamstore.Reader) error {
			rows, err := rd.QueryContext(ctx, `SELECT body FROM requests WHERE `+where, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var body string
				if err := rows.Scan(&body); err != nil {
					return err
				}
				fmt.Fprintln(w, body)
			}
			return rows.Err()
		})
	})
	for _, table := range []string{"requests", "comments"} {
		handle("GET /"+table+"/{id}", func(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
			g, err := p.Check(ctx, table, r.PathValue("id"), ownership.Read)
			if err != nil {
				return err
			}
			where, args, err := g.WhereContext(ctx, table, ownership.Read)
			if err != nil {
				return err
			}
			var body string
			err = st.Read(ctx, func(rd teamstore.Reader) error {
				return rd.QueryRowContext(ctx, `SELECT body FROM "`+table+`" WHERE `+where, args...).Scan(&body)
			})
			if err == nil {
				fmt.Fprintln(w, body)
			}
			return err
		})
	}
	handle("POST /requests", func(ctx context.Context, _ http.ResponseWriter, r *http.Request) error {
		g, err := p.Create(ctx, "requests")
		if err != nil {
			return err
		}
		owner, err := g.Owner("requests")
		if err != nil {
			return err
		}
		return st.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO requests(id,author_email,body) VALUES (?,?,?)", teamstore.NewID(), owner, r.PostFormValue("body"))
			return err
		})
	})
	for _, step := range []struct {
		route, from, to string
		action          ownership.Action
	}{
		{"progress", "open", "resolved", ownership.Edit}, {"confirm", "resolved", "confirmed", ownership.EditOwn},
	} {
		handle("POST /requests/{id}/"+step.route, func(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
			who, _ := gateway.From(ctx)
			if step.action == ownership.Edit && !who.HasRole("volunteer") && !who.HasRole("admin") {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return nil
			}
			g, err := p.Check(ctx, "requests", r.PathValue("id"), step.action)
			if err != nil {
				return err
			}
			where, args, err := g.WhereContext(ctx, "requests", step.action)
			if err != nil {
				return err
			}
			return st.Tx(ctx, func(tx *sql.Tx) error {
				if os.Getenv("ASSIGNED_EXAMPLE_FAULT") == "assignment-input" && step.action == ownership.Edit {
					return ownership.Changed(tx.ExecContext(ctx, "UPDATE requests SET assignee_email=?,state=? WHERE state=? AND "+where, append([]any{r.PostFormValue("assignee_email"), step.to, step.from}, args...)...))
				}
				return ownership.Changed(tx.ExecContext(ctx, "UPDATE requests SET state=? WHERE state=? AND "+where, append([]any{step.to, step.from}, args...)...))
			})
		})
	}
	handle("POST /requests/{id}/comments", func(ctx context.Context, _ http.ResponseWriter, r *http.Request) error {
		g, err := p.CreateUnder(ctx, "comments", r.PathValue("id"))
		if err != nil {
			return err
		}
		where, args, err := g.UnderContext(ctx, "comments")
		if err != nil {
			return err
		}
		return st.Tx(ctx, func(tx *sql.Tx) error {
			return ownership.Changed(tx.ExecContext(ctx, "INSERT INTO comments(id,body,request_id) SELECT ?,?,requests.id FROM requests WHERE "+where, append([]any{teamstore.NewID(), r.PostFormValue("body")}, args...)...))
		})
	})
	o := testkit.Options{Manifest: m, Handler: rt, DB: db, TeamStore: st, Origin: origin, Signer: signer}
	o.Seed = func(t *testing.T, table string, who testkit.Identity, marker string) string {
		key := teamstore.NewID()
		check(t, st.Tx(who.Context(t.Context()), func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO requests(id,author_email,body) VALUES (?,?,?)", key, who.Email, marker)
			return err
		}))
		return key
	}
	o.SeedUnder = func(t *testing.T, table, parent string, who testkit.Identity, marker string) string {
		key := teamstore.NewID()
		check(t, st.Tx(who.Context(t.Context()), func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO comments VALUES (?,?,?)", key, parent, marker)
			return err
		}))
		return key
	}
	o.State = func(t *testing.T, table, key string, who testkit.Identity, state string) {
		check(t, st.Tx(who.Context(t.Context()), func(tx *sql.Tx) error {
			return ownership.Changed(tx.Exec("UPDATE requests SET state=? WHERE id=?", state, key))
		}))
	}
	get := func(path string) *http.Request { return httptest.NewRequest("GET", path, nil) }
	post := func(path, marker string) *http.Request {
		r := httptest.NewRequest("POST", path, strings.NewReader(url.Values{"body": {marker}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	matrixPath := "access-matrix.md"
	if override := os.Getenv("ASSIGNED_EXAMPLE_MATRIX"); override != "" {
		matrixPath = override
	}
	testkit.Run(t, matrixPath, o, map[string]testkit.Action{
		"request.list":     testkit.List("requests", func() *http.Request { return get("/requests") }),
		"request.read":     testkit.OnRecord("requests", func(key string) *http.Request { return get("/requests/" + key) }),
		"request.create":   testkit.Create("requests", func(marker string) *http.Request { return post("/requests", marker) }),
		"request.progress": testkit.OnRecord("requests", func(key string) *http.Request { return post("/requests/"+key+"/progress", "") }),
		"request.confirm":  testkit.OnRecord("requests", func(key string) *http.Request { return post("/requests/"+key+"/confirm", "") }).In("resolved"),
		"comment.read":     testkit.OnRecord("comments", func(key string) *http.Request { return get("/comments/" + key) }),
		"comment.create":   testkit.CreateUnder("comments", func(key, marker string) *http.Request { return post("/requests/"+key+"/comments", marker) }),
	})
}

func TestAssignmentMatrixDiagnosesMistakes(t *testing.T) {
	testkit.SkipInMutationRun(t)
	data, err := os.ReadFile("access-matrix.md")
	check(t, err)
	for _, tc := range []struct{ name, old, replacement, subtest, want string }{
		{"assignment-input", "", "", "/request.progress/role:volunteer", "changed the assignment on requests"},
		{"wrong-role", "| own | own | yes | assigned |", "| assigned | own | yes | assigned |", "", "matrix fixture: assigned on owner"},
		{"create-cell", "| yes | yes | yes | yes |", "| yes | yes | yes | assigned |", "", "matrix fixture: assigned on role:volunteer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAssignedMatrix$"+tc.subtest)
			cmd.Env = append(os.Environ(), "ASSIGNED_EXAMPLE_FAULT="+tc.name)
			if tc.old != "" {
				path := filepath.Join(t.TempDir(), "matrix.md")
				check(t, os.WriteFile(path, []byte(strings.Replace(string(data), tc.old, tc.replacement, 1)), 0600))
				cmd.Env = append(cmd.Env, "ASSIGNED_EXAMPLE_MATRIX="+path)
			}
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("wanted %q: %v, %s", tc.want, err, out)
			}
			if tc.old != "" && strings.Contains(string(out), "access matrix: ") {
				t.Fatalf("configuration counted as a semantic failure: %s", out)
			}
		})
	}
}
