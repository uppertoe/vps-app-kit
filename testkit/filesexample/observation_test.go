//go:build kittest

package filesexample_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/router"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/querycapture"
	"github.com/uppertoe/vps-app-kit/teamstore"
	"github.com/uppertoe/vps-app-kit/testkit"
)

func TestObserveQueriesMeasuresSignedJourneysAndIndex(t *testing.T) {
	o, p := buildWithPolicy(t, false, 1) // alternating teams really evicts and reopens the handles
	teams := []testkit.Identity{{Key: "first", Email: "first@example.org", Roles: []string{"user", "admin"}, Team: "scope-a"}, {Key: "second", Email: "second@example.org", Roles: []string{"user", "admin"}, Team: "scope-b"}}
	for i, who := range teams {
		ctx := who.Context(t.Context())
		if err := o.TeamStore.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		size := 1
		if i == 0 {
			size = 1000
		}
		err := o.TeamStore.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO requests SELECT 'req'||i,?,?, 'synthetic-secret'||i FROM n", size, who.Email, who.Email)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	page := func(who testkit.Identity, path string) {
		req := httptest.NewRequest("GET", origin+path, nil)
		who.Sign(req)
		o.Signer.Sign(req)
		w := httptest.NewRecorder()
		o.Handler.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s: HTTP %d", path, w.Code)
		}
	}
	// A synthetic list page can make one redundant lookup per visible result.
	// The signed request chooses the actual file and its own result count.
	o.Handler.(*router.Router).HandleFunc("GET /scan-fixture", access.Role("admin"), func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		err := o.TeamStore.Read(ctx, func(rd teamstore.Reader) error {
			bodies, err := list(ctx, rd, "SELECT body FROM requests ORDER BY id LIMIT 4")
			if err != nil {
				return err
			}
			lookups := []string{"synthetic-secret1"}
			if req.URL.Query().Has("details") {
				lookups = append(lookups, bodies...)
			}
			for _, body := range lookups {
				var count int
				if err := rd.QueryRowContext(ctx, "SELECT count(*) FROM requests WHERE body = ? /* synthetic-private-comment */", body).Scan(&count); err != nil {
					return err
				}
			}
			return nil
		})
		respond(w, err)
	})
	measure := func(path string) testkit.QueryObservation {
		report, err := testkit.ObserveQueries(t, p, teams, testkit.PlanOptions{}, func() {
			page(teams[0], "/categories")
			for _, who := range teams {
				page(who, "/requests")
				page(who, path)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	baseline := measure("/scan-fixture")
	more := measure("/scan-fixture?details=1")
	if len(baseline.Teams) != 2 || baseline.App.Executions < 1 || baseline.App.Executions != more.App.Executions {
		t.Fatalf("app reports: %+v, %+v", baseline.App, more.App)
	}
	for i, scope := range baseline.Teams {
		if scope.Distinct < 1 || more.Teams[i].Distinct != scope.Distinct || more.Teams[i].Executions != scope.Executions+[]int{4, 1}[i] {
			t.Fatalf("team %d: %+v %+v", i, scope, more.Teams[i])
		}
	}
	countFails := func(s testkit.QueryScopeReport) int {
		n := 0
		for _, f := range s.Findings {
			if f.Level == "fail" {
				n++
			}
		}
		return n
	}
	if countFails(baseline.Teams[0]) == 0 || countFails(baseline.Teams[1]) != 0 {
		t.Fatalf("per-file plans: %+v", baseline)
	}
	ctx := teams[0].Context(t.Context())
	if err := o.TeamStore.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE INDEX request_body ON requests(body)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	indexed := measure("/scan-fixture")
	if countFails(indexed.Teams[0]) != countFails(baseline.Teams[0])-1 {
		t.Fatalf("index did not remove the one lookup scan: %+v -> %+v", baseline, indexed)
	}
	b, err := json.Marshal(indexed)
	if err != nil || strings.Contains(string(b), "synthetic") || strings.Contains(string(b), "scope-a") {
		t.Fatal("fixture material in report")
	}
}

func TestObserveQueriesRefusesIncompleteScopesAndReleasesReservation(t *testing.T) {
	o, p := buildWithPolicy(t, false, 0)
	who := testkit.Identity{Key: "fixture", Team: "scope-a", Email: "one@example.org"}
	ctx := who.Context(t.Context())
	if err := o.TeamStore.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	run := func() {
		var one int
		if err := o.DB.QueryRow("SELECT 1").Scan(&one); err != nil {
			t.Fatal(err)
		}
	}
	observe := func(f func()) error {
		_, err := testkit.ObserveQueries(t, p, []testkit.Identity{who}, testkit.PlanOptions{}, f)
		return err
	}
	if err := observe(run); !errors.Is(err, querycapture.ErrScope) {
		t.Fatalf("missing scope: %v", err)
	}
	err := observe(func() {
		if err := observe(run); !errors.Is(err, querycapture.ErrBusy) {
			t.Fatalf("overlapping capture: %v", err)
		}
		run()
		if err := o.TeamStore.Read(ctx, func(r teamstore.Reader) error { var n int; return r.QueryRowContext(ctx, "SELECT 1").Scan(&n) }); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestObservationNeverCreatesMissingTeamOrChangesTheRowsItPlans(t *testing.T) {
	o, p := buildWithPolicy(t, false, 0)
	who := testkit.Identity{Key: "one", Team: "scope-a"}
	missing := testkit.Identity{Key: "missing", Team: "scope-missing"}
	ctx := who.Context(t.Context())
	if err := o.TeamStore.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	run := func() {
		if _, err := o.DB.Exec("INSERT INTO categories VALUES (?,?)", "private-id", "private-value"); err != nil {
			t.Fatal(err)
		}
		err := o.TeamStore.Read(ctx, func(r teamstore.Reader) error { return r.QueryRowContext(ctx, "SELECT ';'").Scan(new(string)) })
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := testkit.ObserveQueries(t, p, []testkit.Identity{who}, testkit.PlanOptions{}, run)
	if err != nil {
		t.Fatal(err)
	}
	if err = o.DB.QueryRow("SELECT count(*) FROM categories").Scan(&n); err != nil || n != 1 {
		t.Fatalf("analysis changed rows: %d %v", n, err)
	}
	_, err = testkit.ObserveQueries(t, p, []testkit.Identity{who, missing}, testkit.PlanOptions{}, func() {
		if err := o.DB.QueryRow("SELECT 1").Scan(&n); err != nil {
			t.Fatal(err)
		}
		noop := func(teamstore.Reader) error { return nil }
		if err := o.TeamStore.Read(context.Background(), noop); !errors.Is(err, teamstore.ErrNoTeam) {
			t.Fatalf("missing identity: %v", err)
		}
		if err := o.TeamStore.Read(missing.Context(t.Context()), noop); !errors.Is(err, teamstore.ErrNoFile) {
			t.Fatalf("missing file: %v", err)
		}
		if err := o.TeamStore.Read(ctx, func(r teamstore.Reader) error { return r.QueryRowContext(ctx, "SELECT 1").Scan(&n) }); err != nil {
			t.Fatal(err)
		}
	})
	if !errors.Is(err, querycapture.ErrScope) {
		t.Fatalf("missing required team: %v", err)
	}
	if got, err := o.TeamStore.Teams(); err != nil || len(got) != 1 || got[0] != who.Team {
		t.Fatal("observation changed the team file inventory")
	}
	_, err = testkit.ObserveQueries(t, p, []testkit.Identity{who}, testkit.PlanOptions{}, func() {
		if err := o.DB.QueryRow("SELECT 1").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if err := o.TeamStore.Read(ctx, func(r teamstore.Reader) error { return r.QueryRowContext(ctx, "SELECT 1").Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		if err := o.TeamStore.Remove(verified.LifecycleKey, t.Context(), who.Team); err != nil {
			t.Fatal(err)
		}
		o.TeamStore.Revive(verified.LifecycleKey, who.Team)
		if err := o.TeamStore.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
	})
	if !errors.Is(err, querycapture.ErrScope) {
		t.Fatalf("replaced fixture: %v", err)
	}
}

func TestIndependentObservationsAndCleanupAfterPanic(t *testing.T) {
	first, a := buildWithPolicy(t, false, 0)
	second, b := buildWithPolicy(t, false, 0)
	who := testkit.Identity{Key: "one", Team: "scope-a"}
	ctx := who.Context(t.Context())
	for _, o := range []testkit.Options{first, second} {
		if err := o.TeamStore.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run := func(o testkit.Options, n int) {
		var one int
		for range n {
			if err := o.DB.QueryRow("SELECT 1").Scan(&one); err != nil {
				t.Fatal(err)
			}
		}
		if err := o.TeamStore.Read(ctx, func(r teamstore.Reader) error { return r.QueryRowContext(ctx, "SELECT 1").Scan(&one) }); err != nil {
			t.Fatal(err)
		}
	}
	const stopped = "synthetic callback stopped"
	func() {
		defer func() {
			if recover() != stopped {
				t.Fatal("expected the callback to stop")
			}
		}()
		_, _ = testkit.ObserveQueries(t, a, []testkit.Identity{who}, testkit.PlanOptions{}, func() { panic(stopped) })
	}()
	got, err := testkit.ObserveQueries(t, a, []testkit.Identity{who}, testkit.PlanOptions{}, func() {
		other, err := testkit.ObserveQueries(t, b, []testkit.Identity{who}, testkit.PlanOptions{}, func() { run(second, 3); run(first, 1) })
		if err != nil || other.App.Executions != 3 || other.Teams[0].Executions != 1 {
			t.Fatalf("second fixture: %+v %v", other, err)
		}
	})
	if err != nil || got.App.Executions != 1 || got.Teams[0].Executions != 1 {
		t.Fatalf("first fixture: %+v %v", got, err)
	}
}

func TestObservationReturnsFixedAnalysisError(t *testing.T) {
	o, p := buildWithPolicy(t, false, 0)
	who := testkit.Identity{Key: "one", Team: "scope-a"}
	ctx := who.Context(t.Context())
	if err := o.TeamStore.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := testkit.ObserveQueries(t, p, []testkit.Identity{who}, testkit.PlanOptions{}, func() {
		var n int
		if err := o.DB.QueryRow("SELECT count(*) FROM private_fixture_table").Scan(&n); err == nil {
			t.Fatal("fixture should be missing")
		}
		if err := o.TeamStore.Read(ctx, func(r teamstore.Reader) error { return r.QueryRowContext(ctx, "SELECT 1").Scan(&n) }); err != nil {
			t.Fatal(err)
		}
	})
	if err != querycapture.ErrPlan || strings.Contains(err.Error(), "private_fixture_table") {
		t.Fatalf("unsafe or missing plan diagnostic: %v", err)
	}
}
