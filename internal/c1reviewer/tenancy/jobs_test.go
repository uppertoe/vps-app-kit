// target: internal/c1reviewer/tenancy (package tenancy_test)
//
// A job's Check, Visible and Create calls are confined to the tenant the
// job was enqueued in, and a job enqueued with no tenant reaches only the
// baseline, to read it.
package tenancy_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/ownership"
)

type jobResult struct {
	requests  []string
	resources []string
	createErr error
	tenant    string
	editBase  error
}

// runJob enqueues one job from ctx and returns what the job could reach.
func runJob(t *testing.T, p *ownership.Policy, db *sql.DB, ctx context.Context, payload string) jobResult {
	t.Helper()
	q, err := jobs.New(context.Background(), db, jobs.Options{Poll: 5 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu  sync.Mutex
		out *jobResult
	)
	q.Handle("reach", func(jctx context.Context, j jobs.Job) error {
		var r jobResult
		if sc, err := p.Visible(jctx, "requests"); err == nil {
			r.requests = listNoFatal(db, "requests", sc)
		}
		if sc, err := p.Visible(jctx, "resources"); err == nil {
			r.resources = listNoFatal(db, "resources", sc)
		}
		g, err := p.Create(jctx, "requests")
		r.createErr = err
		if err == nil {
			r.tenant, _ = g.Tenant("requests")
		}
		_, r.editBase = p.Check(jctx, "resources", 1, ownership.Edit)
		mu.Lock()
		out = &r
		mu.Unlock()
		return nil
	})
	if _, _, err := q.Enqueue(ctx, "reach", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = q.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		r := out
		mu.Unlock()
		if r != nil {
			return *r
		}
		if time.Now().After(deadline) {
			t.Fatal("the job did not run")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestJobFromATenantIsConfinedToIt(t *testing.T) {
	p, db := setup(t)
	r := runJob(t, p, db, as(adminA), `{"tenant":"beta","workspace":"beta"}`)
	if set(r.requests...) != set("req-a-owner", "req-a-peer") && set(r.requests...) != set() {
		t.Errorf("the alpha job listed requests [%s]", set(r.requests...))
	}
	for _, b := range r.requests {
		if b == "req-b-owner" || b == "req-b-boss" {
			t.Errorf("the alpha job reached beta's %s", b)
		}
	}
	for _, b := range r.resources {
		if b == "res-b" {
			t.Error("the alpha job reached beta's resource")
		}
	}
	if r.createErr == nil && r.tenant != "alpha" {
		t.Errorf("the alpha job would store tenant %q", r.tenant)
	}
	if r.editBase == nil {
		t.Error("the alpha job may change the baseline")
	}
}

// A payload naming a tenant is never read, even when the job has none.
func TestJobWithNoTenantReachesOnlyTheBaselineToRead(t *testing.T) {
	p, db := setup(t)
	for _, ctx := range []context.Context{noIdentity(), as(adminNil)} {
		r := runJob(t, p, db, ctx, `{"tenant":"alpha"}`)
		if len(r.requests) != 0 {
			t.Errorf("a job with no tenant listed requests %v", r.requests)
		}
		for _, b := range r.resources {
			if b != "res-baseline" {
				t.Errorf("a job with no tenant listed the resource %q", b)
			}
		}
		if r.createErr == nil {
			t.Errorf("a job with no tenant may add a request (tenant %q)", r.tenant)
		} else if !errors.Is(r.createErr, ownership.ErrNoTenant) && !errors.Is(r.createErr, ownership.ErrNotFound) {
			t.Errorf("a job with no tenant: %v", r.createErr)
		}
		if r.editBase == nil {
			t.Error("a job with no tenant may change the baseline")
		}
	}
}

// listNoFatal is bodies for a job's goroutine, where t.Fatal must not be
// called; an error shows as a marker the assertions will reject.
func listNoFatal(db *sql.DB, table string, sc ownership.Scope) []string {
	cond, args, err := sc.Where(table)
	if err != nil {
		return []string{"error: " + err.Error()}
	}
	rows, err := db.Query(`SELECT body FROM "`+table+`" WHERE `+cond+` ORDER BY body`, args...)
	if err != nil {
		return []string{"error: " + err.Error()}
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b string
		_ = rows.Scan(&b)
		out = append(out, b)
	}
	return out
}
