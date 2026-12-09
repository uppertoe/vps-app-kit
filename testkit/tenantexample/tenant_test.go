// Package tenantexample is a small app that keeps its requests, its
// resources and its notes apart for each workspace, so its matrix carries a
// column for the administrator in another tenant. The resources hold a
// shared baseline every workspace reads, and the notes a read flag that
// shares a note within its workspace only. It is a package of its own because Unrestricted's
// registry belongs to the program.
package tenantexample_test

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

var everyRequest = ownership.Unrestricted("requests", "Only the test of a broken requests page reads every workspace's requests")

func get(path string) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, path, nil)
	return r
}

func post(path string, form url.Values) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestTenantMatrix(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL, closed INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE resources (id INTEGER PRIMARY KEY, workspace TEXT, body TEXT NOT NULL);
		CREATE TABLE notes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, shared INTEGER, body TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load("app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The signer sets the settings an app that declares tenancy needs, so
	// it comes before ownership.New.
	signer := testkit.SignedIdentity(t, "example")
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
	isAdmin := func(r *http.Request) bool {
		id, _ := gateway.From(r.Context())
		return id.HasRole("admin")
	}
	// No tenancy option: ownership.New has already told the router to take
	// the tenant from the signed assertion, because app.yaml declares
	// tenancy, so the router must enforce the assertion.
	verifier, err := gateway.VerifierFromEnv("example", nil)
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: origin, App: "example", Assertion: verifier})
	list := func(table string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			sc, err := own.Visible(r.Context(), table)
			if err != nil {
				failed(w, err)
				return
			}
			cond, args, _ := sc.Where(table)
			rows, err := db.QueryContext(r.Context(), `SELECT body FROM `+table+` WHERE `+cond+` ORDER BY id`, args...)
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
		}
	}
	rt.HandleFunc("GET /resources", access.Role("user"), list("resources"))
	rt.HandleFunc("GET /notes", access.Role("user"), list("notes"))
	rt.HandleFunc("GET /notes/{id}", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "notes", r.PathValue("id"), ownership.Read)
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := g.Where("notes", ownership.Read)
		var b string
		if err := db.QueryRowContext(r.Context(), `SELECT body FROM notes WHERE `+cond, args...).Scan(&b); err != nil {
			failed(w, ownership.ErrNotFound)
			return
		}
		fmt.Fprint(w, b)
	})
	rt.HandleFunc("POST /resources/{id}/rename", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "resources", r.PathValue("id"), ownership.Edit)
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := g.Where("resources", ownership.Edit)
		if bug == "scope-changes-baseline" {
			// The mistake: a change built from the reader's Scope, which
			// admits the shared baseline.
			sc, _ := own.Visible(r.Context(), "resources")
			cond, args, _ = sc.Where("resources")
		}
		if _, err := db.ExecContext(r.Context(), `UPDATE resources SET body = body || ' (renamed)' WHERE `+cond, args...); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/resources", http.StatusSeeOther)
	})
	rt.HandleFunc("GET /requests", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		sc, err := own.Visible(r.Context(), "requests")
		if bug == "admin-lists-every-tenant" && isAdmin(r) {
			sc, err = everyRequest.Scope(), nil
		}
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := sc.Where("requests")
		rows, err := db.QueryContext(r.Context(), `SELECT body FROM requests WHERE `+cond+` ORDER BY id`, args...)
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
	rt.HandleFunc("GET /requests/{id}", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "requests", r.PathValue("id"), ownership.Read)
		if bug == "admin-reads-every-tenant" && isAdmin(r) {
			g, err = everyRequest.Grant(r.PathValue("id"), ownership.Read), nil
		}
		if err != nil {
			failed(w, err)
			return
		}
		id, _ := g.Record("requests", ownership.Read)
		var b string
		if err := db.QueryRowContext(r.Context(), `SELECT body FROM requests WHERE id = ?`, id).Scan(&b); err != nil {
			failed(w, ownership.ErrNotFound)
			return
		}
		fmt.Fprint(w, b)
	})
	rt.HandleFunc("POST /requests/{id}/close", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "requests", r.PathValue("id"), ownership.Edit)
		if err != nil {
			failed(w, err)
			return
		}
		cond, args, _ := g.Where("requests", ownership.Edit)
		if err := ownership.Changed(db.ExecContext(r.Context(), `UPDATE requests SET closed = 1 WHERE `+cond, args...)); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/requests", http.StatusSeeOther)
	})
	rt.HandleFunc("POST /requests", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Create(r.Context(), "requests")
		if err != nil {
			failed(w, err)
			return
		}
		owner, _ := g.Owner("requests")
		tenant, err := g.Tenant("requests")
		if err != nil {
			failed(w, err)
			return
		}
		if bug == "tenant-from-form" && r.FormValue("workspace") != "" {
			tenant = r.FormValue("workspace")
		}
		if _, err := db.ExecContext(r.Context(), `INSERT INTO requests(author_email, workspace, body) VALUES (?, ?, ?)`, owner, tenant, r.FormValue("body")); err != nil {
			failed(w, err)
			return
		}
		http.Redirect(w, r, "/requests", http.StatusSeeOther)
	})
	testkit.Run(t, "access-matrix.md", testkit.Options{
		Signer:   signer,
		Handler:  rt,
		Origin:   origin,
		Manifest: m,
		DB:       db,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			var res sql.Result
			var err error
			switch table {
			case "requests":
				res, err = db.Exec(`INSERT INTO requests(author_email, workspace, body) VALUES (?, ?, ?)`, owner.Email, owner.Tenant, "Request "+marker)
			case "resources":
				res, err = db.Exec(`INSERT INTO resources(workspace, body) VALUES (?, ?)`, owner.Tenant, "Resource "+marker)
			case "notes":
				res, err = db.Exec(`INSERT INTO notes(author_email, workspace, body) VALUES (?, ?, ?)`, owner.Email, owner.Tenant, "Note "+marker)
			}
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
	}, map[string]testkit.Action{
		"request.list":  testkit.List("requests", func() *http.Request { return get("/requests") }),
		"request.read":  testkit.OnRecord("requests", func(key string) *http.Request { return get("/requests/" + key) }),
		"request.close": testkit.OnRecord("requests", func(key string) *http.Request { return post("/requests/"+key+"/close", url.Values{}) }),
		"request.add": testkit.Create("requests", func(marker string) *http.Request {
			return post("/requests", url.Values{"body": {"Request " + marker}})
		}),
		"resource.list":   testkit.List("resources", func() *http.Request { return get("/resources") }),
		"resource.rename": testkit.OnRecord("resources", func(key string) *http.Request { return post("/resources/"+key+"/rename", url.Values{}) }),
		"note.list":       testkit.List("notes", func() *http.Request { return get("/notes") }),
		"note.read":       testkit.OnRecord("notes", func(key string) *http.Request { return get("/notes/" + key) }),
	})
}

// Each cross-tenant mistake must fail the matrix.
func TestTenantMistakesAreCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistakes; it is not one")
	}
	if testing.Short() {
		t.Skip("runs the test binary once per mistake")
	}
	for name, want := range map[string]string{
		"admin-lists-every-tenant": "`request.list` by admin answered 200 with a record of outsider's in requests",
		"admin-reads-every-tenant": "`request.read` by outsider on owner's record was allowed",
		"tenant-from-form":         "saved the record in the tenant \"tenant-a\" instead of \"tenant-b\"",
		"scope-changes-baseline":   "changed a shared baseline record in resources",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestTenantMatrix$", "-test.count=1")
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

// The example app's tenants expire cleanly: testkit.Lifecycle.
func TestTenantLifecycle(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL, closed INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE resources (id INTEGER PRIMARY KEY, workspace TEXT, body TEXT NOT NULL);
		CREATE TABLE notes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, shared INTEGER, body TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if bug == "undeclared-tenant-table" {
		if _, err := db.Exec(`CREATE TABLE archive (id INTEGER PRIMARY KEY, workspace TEXT, body TEXT)`); err != nil {
			t.Fatal(err)
		}
	}
	m, err := manifest.Load("app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	testkit.SignedIdentity(t, "example")
	if bug == "undeclared-tenant-table" {
		// ownership.New now refuses the undeclared table at start-up; listing
		// it as global lets this test show that Lifecycle still names it.
		m.Tenancy.Global = append(m.Tenancy.Global, manifest.GlobalTable{Table: "archive", Reason: "The test hides a tenant column from the policy"})
	}
	own, err := ownership.New(context.Background(), db, m)
	if err != nil {
		t.Fatal(err)
	}
	testkit.Lifecycle(t, testkit.Options{Manifest: m, DB: db, Origin: origin,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			var res sql.Result
			var err error
			switch table {
			case "requests":
				res, err = db.Exec(`INSERT INTO requests(author_email, workspace, body) VALUES (?, ?, ?)`, owner.Email, owner.Tenant, "Request "+marker)
			case "resources":
				res, err = db.Exec(`INSERT INTO resources(workspace, body) VALUES (?, ?)`, owner.Tenant, "Resource "+marker)
			case "notes":
				res, err = db.Exec(`INSERT INTO notes(author_email, workspace, body) VALUES (?, ?, ?)`, owner.Email, owner.Tenant, "Note "+marker)
			}
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		}}, own)
}

// testkit.Lifecycle names a table holding a tenant column that app.yaml
// does not declare, whose rows Expire would leave behind.
func TestLifecycleCatchesAnUndeclaredTenantTable(t *testing.T) {
	if bug != "" || testing.Short() {
		t.Skip("runs the test binary with the mistake")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTenantLifecycle$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TESTKIT_BUG=undeclared-tenant-table")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "archive has a column workspace") {
		t.Fatalf("Lifecycle passed an app with an undeclared tenant table:\n%s", out)
	}
}
