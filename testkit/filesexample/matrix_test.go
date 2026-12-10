package filesexample_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/teamstore"
	"github.com/uppertoe/vps-app-kit/testkit"
)

func form(path, body string) *http.Request {
	r := httptest.NewRequest("POST", path, strings.NewReader(url.Values{"body": {body}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if os.Getenv("MATRIX_FILES_BUG") == "binding" {
		r.Header.Set("X-Kit-Team", "wrong-team")
	}
	return r
}

func TestFilesMatrix(t *testing.T) {
	o := build(t, os.Getenv("MATRIX_FILES_BUG") == "leak")
	st := o.TeamStore
	o.Seed = func(t *testing.T, table string, owner testkit.Identity, marker string) string {
		key := teamstore.NewID()
		if table == "categories" {
			if _, err := o.DB.Exec(`INSERT INTO categories VALUES (?, ?)`, key, marker); err != nil {
				t.Fatal(err)
			}
			return key
		}
		if err := st.Tx(owner.Context(t.Context()), func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO requests VALUES (?, ?, ?, ?)`, key, owner.Email, owner.Email, marker)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return key
	}
	o.SeedUnder = func(t *testing.T, table, parent string, owner testkit.Identity, marker string) string {
		key := teamstore.NewID()
		if err := st.Tx(owner.Context(t.Context()), func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO comments VALUES (?, ?, ?)`, key, parent, marker)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return key
	}
	switch os.Getenv("MATRIX_FILES_BUG") {
	case "scope":
		for i := range o.Manifest.Records {
			if o.Manifest.Records[i].Table == "categories" {
				o.Manifest.Records[i].Scope = "team"
			}
		}
	case "store":
		o.TeamStore = new(teamstore.Store)
	case "queries":
		o.Queries = new(testkit.Queries)
	}
	get := func(path string) *http.Request { return httptest.NewRequest("GET", path, nil) }
	testkit.Run(t, "access-matrix.md", o, map[string]testkit.Action{
		"category.list": testkit.List("categories", func() *http.Request { return get("/categories") }),
		"category.add":  testkit.Create("categories", func(marker string) *http.Request { return form("/categories", marker) }),
		"request.list":  testkit.List("requests", func() *http.Request { return get("/requests") }),
		"request.read":  testkit.OnRecord("requests", func(key string) *http.Request { return get("/requests/" + key) }),
		"request.onbehalf": testkit.CreateOnBehalf("requests", func(member, marker string) *http.Request {
			v := url.Values{"member": {member}, "body": {marker}}
			r := httptest.NewRequest("POST", "/admin/requests", strings.NewReader(v.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}),
		"request.add":   testkit.Create("requests", func(marker string) *http.Request { return form("/requests", marker) }),
		"request.close": testkit.OnRecord("requests", func(key string) *http.Request { return form("/requests/"+key+"/close", "") }),
		"comment.read":  testkit.OnRecord("comments", func(key string) *http.Request { return get("/comments/" + key) }),
		"comment.add":   testkit.CreateUnder("comments", func(parent, marker string) *http.Request { return form("/requests/"+parent+"/comments", marker) }),
	})
}

func TestFilesMatrixDiagnosesMistakes(t *testing.T) {
	testkit.SkipInMutationRun(t)
	for _, tc := range []struct{ bug, subtests, want string }{
		{"store", "", "matrix fixture: pass the team store"},
		{"scope", "/category.list/owner", "matrix fixture: reading seeded categories record"},
		{"queries", "", "matrix fixture: Options.Queries counts only the app database"},
		{"binding", "/request.add/admin", "matrix fixture: POST /requests as admin answered 409"},
		{"duplicate", "/request.add/admin", "access matrix: a write saved its requests record in both tenant-a and tenant-b"},
		{"recorder", "/request.onbehalf/admin", "in requests.entered_by instead of"},
		{"leak", "/(category.list|request.list)", "access matrix: `request.list` by outsider answered 200 with a record of"},
	} {
		t.Run(tc.bug, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestFilesMatrix$"+tc.subtests)
			cmd.Env = append(os.Environ(), "MATRIX_FILES_BUG="+tc.bug)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Fatalf("wanted %q, got %v:\n%s", tc.want, err, out)
			}
		})
	}
}
