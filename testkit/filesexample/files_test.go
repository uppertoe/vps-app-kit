// Package filesexample is a small app whose teams keep their requests in a
// file each, to prove testkit.TwoFiles passes a correct app and catches one
// that reads a record across teams. It is a package of its own because the
// router's record of the team files belongs to the program.
package filesexample_test

import (
	"context"
	"database/sql"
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
func build(t *testing.T, leaky bool) (http.Handler, *testkit.Signer) {
	signer := testkit.SignedIdentity(t, "example")
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: fstest.MapFS{
		"0001_requests.sql": {Data: []byte(`CREATE TABLE requests (id TEXT PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL)`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m, err := manifest.Load("app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ownership.NewWithStore(context.Background(), db, st, m); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var remembered []string
	verifier, err := gateway.VerifierFromEnv("example", nil)
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: origin, App: "example", Assertion: verifier})
	rt.HandleFunc("POST /requests", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		body := r.PostFormValue("body")
		err := st.Tx(r.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO requests(id, author_email, body) VALUES (?, 'p@example.org', ?)`, teamstore.NewID(), body)
			return err
		})
		if err != nil {
			http.Error(w, err.Error(), 500)
		}
	})
	rt.HandleFunc("GET /requests", access.Role("user"), func(w http.ResponseWriter, r *http.Request) {
		var bodies []string
		err := st.Read(r.Context(), func(rd teamstore.Reader) error {
			rows, err := rd.QueryContext(r.Context(), `SELECT body FROM requests`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var b string
				if err := rows.Scan(&b); err != nil {
					return err
				}
				bodies = append(bodies, b)
			}
			return rows.Err()
		})
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if leaky {
			mu.Lock()
			remembered = append(remembered, bodies...)
			bodies = append([]string(nil), remembered...)
			mu.Unlock()
		}
		fmt.Fprint(w, strings.Join(bodies, "\n"))
	})
	return rt, signer
}

func run(t *testing.T, leaky bool) {
	h, signer := build(t, leaky)
	testkit.TwoFiles(t, testkit.TwoFilesOptions{
		Handler: h, Origin: origin, Signer: signer,
		Create: func(t *testing.T, do func(*http.Request) *http.Response, team string) string {
			marker := "record-of-" + team
			r, _ := http.NewRequest(http.MethodPost, "/requests", strings.NewReader(url.Values{"body": {marker}, "kit_team": {team}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp := do(r)
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode >= 300 {
				t.Fatalf("creating as %s: %d %s", team, resp.StatusCode, b)
			}
			return marker
		},
		Routes: []string{"/requests"},
	})
}

func TestTwoFilesPassesACorrectApp(t *testing.T) { run(t, false) }

func TestTwoFilesCatchesALeak(t *testing.T) {
	if os.Getenv("FILESEXAMPLE_LEAK") == "1" {
		run(t, true)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTwoFilesCatchesALeak$", "-test.count=1")
	cmd.Env = append(os.Environ(), "FILESEXAMPLE_LEAK=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "shows tenant-a's record") {
		t.Fatalf("the leaking app was not caught (%v):\n%s", err, out)
	}
}
