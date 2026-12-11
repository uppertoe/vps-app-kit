// target: internal/c4reviewer/expire (package expire_test)
//
// Reviewer tests for C4: (*Policy).Expire and (*Policy).Usage on the
// declared tables. No hook is registered in this binary, so these tests
// see only the transaction over the declared tables.
package expire_test

import (
	"context"

	"errors"

	"sync"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/ownership"
)

var bg = context.Background()

func TestExpireDeletesOnlyTheNamedTeamsRows(t *testing.T) {
	for _, team := range fixture.Valid {
		t.Run(team, func(t *testing.T) {
			p, db := fixture.Setup(t)
			before := fixture.Rows(t, db)
			want, wantTotal := fixture.Expected(before, team)
			if wantTotal == 0 {
				t.Fatal("fixture seeded nothing for the team")
			}
			got, total, err := fixture.Expire(bg, p, team)
			if err != nil {
				t.Fatal(err)
			}
			fixture.CheckOnlyTeamGone(t, before, fixture.Rows(t, db), team)
			if !fixture.SameCounts(got, want) || total != wantTotal {
				t.Errorf("Expire returned %v total %d, want %v total %d", got, total, want, wantTotal)
			}
		})
	}
}

func TestFixtureSeedsTheTeamInEveryDeclaredTable(t *testing.T) {
	_, db := fixture.Setup(t)
	per, _ := fixture.Expected(fixture.Rows(t, db), fixture.Target)
	for _, tbl := range fixture.Declared {
		if per[tbl] == 0 {
			t.Errorf("no %s row in %s", fixture.Target, tbl)
		}
	}
}

func TestInvalidTeamsAreRefusedAndNothingIsDeleted(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	for _, team := range fixture.Invalid {
		if gateway.ValidTeam(team) {
			t.Fatalf("fixture error: %q is valid", team)
		}
		u, ut, err := fixture.Usage(bg, p, team)
		if !errors.Is(err, ownership.ErrNoTeam) {
			t.Errorf("Usage(%q): err %v, want ErrNoTeam", team, err)
		}
		if ut != 0 || fixture.Sum(u) != 0 {
			t.Errorf("Usage(%q) counted %v total %d on refusal", team, u, ut)
		}
		e, et, err := fixture.Expire(bg, p, team)
		if !errors.Is(err, ownership.ErrNoTeam) {
			t.Errorf("Expire(%q): err %v, want ErrNoTeam", team, err)
		}
		if et != 0 || fixture.Sum(e) != 0 {
			t.Errorf("Expire(%q) reported %v total %d on refusal", team, e, et)
		}
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "refused Expire calls")
}

func TestUsageCountsExactlyWhatExpireDeletes(t *testing.T) {
	for _, team := range fixture.Valid {
		t.Run(team, func(t *testing.T) {
			p, db := fixture.Setup(t)
			before := fixture.Rows(t, db)
			u, ut, err := fixture.Usage(bg, p, team)
			if err != nil {
				t.Fatal(err)
			}
			fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "Usage")
			want, wantTotal := fixture.Expected(before, team)
			if !fixture.SameCounts(u, want) || ut != wantTotal {
				t.Errorf("Usage = %v total %d, want %v total %d", u, ut, want, wantTotal)
			}
			if fixture.Sum(u) != ut {
				t.Errorf("Usage's total %d is not the sum of its tables %v", ut, u)
			}
			e, et, err := fixture.Expire(bg, p, team)
			if err != nil {
				t.Fatal(err)
			}
			if !fixture.SameCounts(u, e) || ut != et {
				t.Errorf("Usage said %v (%d), Expire deleted %v (%d)", u, ut, e, et)
			}
			// What Expire reports must match what actually left the database,
			// so that a cascade it did not count shows up here.
			gone := int64(len(before) - len(fixture.Rows(t, db)))
			if gone != et {
				t.Errorf("Expire reported %d rows, %d rows left the database", et, gone)
			}
		})
	}
}

func TestUsageNamesOnlyDeclaredTables(t *testing.T) {
	p, _ := fixture.Setup(t)
	u, _, err := fixture.Usage(bg, p, fixture.Target)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, d := range fixture.Declared {
		declared[d] = true
	}
	for k := range u {
		if !declared[k] {
			t.Errorf("Usage names %q, which app.yaml does not declare", k)
		}
	}
}

func TestExpireIsIdempotent(t *testing.T) {
	p, db := fixture.Setup(t)
	if _, _, err := fixture.Expire(bg, p, fixture.Target); err != nil {
		t.Fatal(err)
	}
	mid := fixture.Rows(t, db)
	for i := 0; i < 3; i++ {
		e, et, err := fixture.Expire(bg, p, fixture.Target)
		if err != nil || et != 0 || fixture.Sum(e) != 0 {
			t.Errorf("repeat %d: %v total %d err %v; want zeros and no error", i, e, et, err)
		}
	}
	fixture.CheckUnchanged(t, mid, fixture.Rows(t, db), "a repeated Expire")
	u, ut, err := fixture.Usage(bg, p, fixture.Target)
	if err != nil || ut != 0 || fixture.Sum(u) != 0 {
		t.Errorf("Usage after Expire: %v total %d err %v", u, ut, err)
	}
	_, nt, err := fixture.Expire(bg, p, "never-seen")
	if err != nil || nt != 0 {
		t.Errorf("Expire of an unknown team: total %d err %v; want 0 and no error", nt, err)
	}
}

func TestCancelledContextDeletesNothing(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, _, err := fixture.Expire(ctx, p, fixture.Target); err == nil {
		t.Error("Expire with a cancelled context returned no error")
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "a cancelled Expire")
}

func TestExpireIgnoresTheCallersIdentity(t *testing.T) {
	ids := map[string]gateway.Identity{
		"administrator in ws-b": {Email: "boss@example.org", Roles: []string{"user", "admin"}, Team: "ws-b"},
		"owner in ws-a":         {Email: "owner@example.org", Roles: []string{"user"}, Team: "ws-a"},
		"administrator no team": {Email: "admin@example.org", Roles: []string{"user", "admin"}},
		"card":                  {Card: "Test card", Roles: []string{"user", "admin"}},
	}
	for name, id := range ids {
		t.Run(name, func(t *testing.T) {
			p, db := fixture.Setup(t)
			ctx := verified.Mark(gateway.WithIdentity(bg, id), id.Team)
			before := fixture.Rows(t, db)
			if _, _, err := fixture.Expire(ctx, p, fixture.Target); err != nil {
				t.Fatal(err)
			}
			fixture.CheckOnlyTeamGone(t, before, fixture.Rows(t, db), fixture.Target)
			if _, _, err := fixture.Expire(ctx, p, ""); !errors.Is(err, ownership.ErrNoTeam) {
				t.Errorf("Expire with an empty team took the team from the identity: %v", err)
			}
		})
	}
}

func TestConcurrentExpiresAreSerialisedAndIdempotent(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	_, wantTotal := fixture.Expected(before, fixture.Target)
	const n = 12
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		totals []int64
		errs   []error
	)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, et, err := fixture.Expire(bg, p, fixture.Target)
			mu.Lock()
			totals = append(totals, et)
			if err != nil {
				errs = append(errs, err)
			}
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Errorf("concurrent Expire calls failed: %v", errs)
	}
	var sum int64
	nonzero := 0
	for _, x := range totals {
		sum += x
		if x != 0 {
			nonzero++
		}
	}
	if sum != wantTotal || nonzero != 1 {
		t.Errorf("concurrent totals %v: sum %d (want %d) across %d calls (want exactly 1 nonzero)", totals, sum, wantTotal, nonzero)
	}
	fixture.CheckOnlyTeamGone(t, before, fixture.Rows(t, db), fixture.Target)
}

func TestConcurrentExpiresOfNeighboursStayApart(t *testing.T) {
	p, db := fixture.Setup(t)
	before := fixture.Rows(t, db)
	targets := []string{"ws-a", "ws_a", "ws"}
	var wg sync.WaitGroup
	errs := make([]error, len(targets))
	totals := make([]int64, len(targets))
	for i, tn := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, totals[i], errs[i] = fixture.Expire(bg, p, tn)
		}()
	}
	wg.Wait()
	after := fixture.Rows(t, db)
	for i, tn := range targets {
		if errs[i] != nil {
			t.Errorf("%s: %v", tn, errs[i])
		}
		_, want := fixture.Expected(before, tn)
		if totals[i] != want {
			t.Errorf("%s: deleted %d, want %d", tn, totals[i], want)
		}
	}
	for k, r := range before {
		gone := true
		if _, ok := after[k]; ok {
			gone = false
		}
		should := (r.Of("ws-a") || r.Of("ws_a") || r.Of("ws"))
		if gone != should {
			t.Errorf("%s: gone=%v want %v", r, gone, should)
		}
	}
}

func TestExpireAcceptsTheLongestValidTeam(t *testing.T) {
	p, db := fixture.Setup(t)
	db.Seed(t, fixture.Long64)
	db.Seed(t, fixture.Long64[:63])
	before := fixture.Rows(t, db)
	_, want := fixture.Expected(before, fixture.Long64)
	_, got, err := fixture.Expire(bg, p, fixture.Long64)
	if err != nil || got != want || got == 0 {
		t.Fatalf("expire: %d, want %d, %v", got, want, err)
	}
	fixture.CheckOnlyTeamGone(t, before, fixture.Rows(t, db), fixture.Long64)
}
