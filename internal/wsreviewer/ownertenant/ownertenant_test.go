// Package ownertenant is a small app with workspaces whose deliberate
// mistakes reach records by email address alone. Only C4's fixed identity,
// the Owner's address and roles in TenantB, can catch them: the
// administrator in another tenant has another address, and every other
// identity is in the Owner's own workspace.
package ownertenant_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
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

var bug = os.Getenv("WS_OWNERTENANT_BUG")

var everyRequest = ownership.Unrestricted("requests", "Only the reviewer's test of a mistake reads every workspace's requests")

func TestOwnerTenantMatrix(t *testing.T) {
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, workspace TEXT, body TEXT NOT NULL)`); err != nil {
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
	jar, err := device.NewJar("0123456789abcdef0123456789abcdef-ownertenant", origin)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := gateway.VerifierFromEnv("example", nil)
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: origin, App: "example", Assertion: verifier, Jar: jar})
	write := func(w http.ResponseWriter, rows interface {
		Next() bool
		Scan(...any) error
		Close() error
	}) {
		defer rows.Close()
		for rows.Next() {
			var b string
			_ = rows.Scan(&b)
			fmt.Fprintln(w, b)
		}
	}
	rt.HandleFunc("GET /requests", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		sc, err := own.Visible(r.Context(), "requests")
		if err != nil {
			http.Error(w, "failed", 500)
			return
		}
		cond, args, _ := sc.Where("requests")
		if bug == "list-by-email" {
			// The mistake: the person's own requests, by address alone.
			id, _ := gateway.From(r.Context())
			cond, args, _ = everyRequest.Scope().Where("requests")
			cond = "(" + cond + ") AND (author_email = ? OR workspace = ?)"
			args = append(args, id.Email, id.Tenant)
			if !id.HasRole("admin") {
				cond += " AND author_email = ?"
				args = append(args, id.Email)
			}
		}
		rows, err := db.QueryContext(r.Context(), `SELECT body FROM requests WHERE `+cond+` ORDER BY id`, args...)
		if err != nil {
			http.Error(w, "failed", 500)
			return
		}
		write(w, rows)
	})
	rt.HandleFunc("GET /requests/{id}", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		g, err := own.Check(r.Context(), "requests", r.PathValue("id"), ownership.Read)
		if err != nil && bug == "read-by-email" {
			// The mistake: an author may always open their own request,
			// checked by address alone.
			id, _ := gateway.From(r.Context())
			var author string
			if db.QueryRowContext(r.Context(), `SELECT author_email FROM requests WHERE id = ?`, r.PathValue("id")).Scan(&author) == nil && author == id.Email {
				g, err = everyRequest.Grant(r.PathValue("id"), ownership.Read), nil
			}
		}
		if err != nil {
			http.Error(w, "There is no such page.", http.StatusNotFound)
			return
		}
		key, _ := g.Record("requests", ownership.Read)
		var b string
		if err := db.QueryRowContext(r.Context(), `SELECT body FROM requests WHERE id = ?`, key).Scan(&b); err != nil {
			http.Error(w, "There is no such page.", http.StatusNotFound)
			return
		}
		fmt.Fprint(w, b)
	})
	get := func(path string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, path, nil)
		return r
	}
	testkit.Run(t, "access-matrix.md", testkit.Options{
		Signer: signer, Handler: rt, Origin: origin, Manifest: m, DB: db,
		Seed: func(t *testing.T, table string, owner testkit.Identity, marker string) string {
			res, err := db.Exec(`INSERT INTO requests(author_email, workspace, body) VALUES (?, ?, ?)`, owner.Email, owner.Tenant, "Request "+marker)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := res.LastInsertId()
			return fmt.Sprint(id)
		},
	}, map[string]testkit.Action{
		"request.list": testkit.List("requests", func() *http.Request { return get("/requests") }),
		"request.read": testkit.OnRecord("requests", func(key string) *http.Request { return get("/requests/" + key) }),
	})
}

// C4: testkit.Run catches each mistake with the Owner's address in
// another workspace, with no new matrix column.
func TestOwnerInAnotherTenantIsCaught(t *testing.T) {
	if bug != "" {
		t.Skip("this test runs the mistakes; it is not one")
	}
	for _, name := range []string{"list-by-email", "read-by-email"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestOwnerTenantMatrix$", "-test.count=1")
			cmd.Env = append(os.Environ(), "WS_OWNERTENANT_BUG="+name)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the matrix passed an app that reaches records by address alone (%s):\n%s", name, out)
			}
			if !strings.Contains(string(out), "access matrix: ") {
				t.Fatalf("the failure is not the matrix's:\n%s", out)
			}
		})
	}
}
