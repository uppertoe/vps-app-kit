// target: internal/c6reviewer/unchanged (package unchanged_test)
//
// "Apps that declare no events behave exactly as before: no job kind, no
// setting read, no request made" (design, "What must not change").
package unchanged_test

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/jobs"
)

// kit_jobs has the columns of the base and C5, and no more: C6 stores the
// team in C1's tenant column and adds nothing.
func TestJobsTableUnchanged(t *testing.T) {
	db := fixture.OpenDB(t)
	fixture.NewQueue(t, db, 1)
	rs, err := db.Query(`SELECT name FROM pragma_table_info('kit_jobs')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var got []string
	for rs.Next() {
		var n string
		_ = rs.Scan(&n)
		got = append(got, n)
	}
	sort.Strings(got)
	want := []string{"attempts", "created_at", "ephemeral", "id", "idem_key", "kind", "last_error", "locked_by", "locked_until", "max_attempts", "payload", "run_at", "state", "tenant", "updated_at"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kit_jobs columns %v, want %v", got, want)
	}
}

// Manifests that parsed before parse the same, with no events; the events
// key is the only new key.
func TestManifestsWithoutEventsUnchanged(t *testing.T) {
	for _, body := range []string{
		fixture.Head + fixture.RecordsPlain,
		fixture.Head + fixture.Teams + fixture.Records,
		fixture.Head,
	} {
		m, err := fixture.ParseYAML(body)
		if err != nil {
			t.Errorf("a manifest without events was refused: %v", err)
			continue
		}
		if len(fixture.Declared(m)) != 0 {
			t.Errorf("declared %v with no events key", fixture.Declared(m))
		}
	}
}

// An app without events that builds an emitter anyway (with or without
// options) registers no job kind, reads nothing, and Emit enqueues and
// sends nothing.
func TestNoEventsMeansNoKindAndNoRequest(t *testing.T) {
	for _, teamScoped := range []bool{true, false} {
		ep := fixture.NewEndpoint(t, fixture.Behaviour{})
		db := fixture.OpenDB(t)
		q, _ := fixture.NewQueue(t, db, 1)
		body := fixture.Head + fixture.RecordsPlain
		if teamScoped {
			body = fixture.Head + fixture.Teams + fixture.Records
		}
		m, err := fixture.ParseYAML(body)
		if err != nil {
			t.Fatal(err)
		}
		e, err := fixture.New(q, m, fixture.Options(ep.URL, fixture.Token))
		if err != nil {
			t.Logf("teamScoped=%v: events.New refused an app with no events: %v (acceptable only if documented)", teamScoped, err)
		}
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("teamScoped=%v: kit.event is registered in an app with no events: %v", teamScoped, p)
				}
			}()
			q.Handle(fixture.Kind, func(context.Context, jobs.Job) error { return nil })
		}()
		fixture.Start(t, q)
		if e != nil {
			for wire, n := range fixture.Vocabulary() {
				if err := fixture.Emit(fixture.Member("alpha"), e, n); err == nil {
					t.Errorf("teamScoped=%v: Emit(%s) accepted in an app with no events", teamScoped, wire)
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
		if n := len(fixture.Rows(t, db, "")); n != 0 {
			t.Errorf("teamScoped=%v: %d jobs", teamScoped, n)
		}
		if n := ep.Conns(); n != 0 {
			t.Errorf("teamScoped=%v: %d connections to the endpoint", teamScoped, n)
		}
	}
}

// With a bad EVENTS_URL in the environment, an app with no events starts:
// it reads no setting. (An app with events and the same setting refuses to
// start, in package settings.)
func TestNoEventsIgnoresTheEnvironment(t *testing.T) {
	t.Setenv("EVENTS_URL", "https://example.com/collect?x=1")
	t.Setenv("EVENTS_TOKEN", "short")
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 1)
	m, err := fixture.ParseYAML(fixture.Head + fixture.RecordsPlain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.New(q, m, fixture.Options("", "")); err != nil {
		t.Errorf("an app with no events refused to start: %v", err)
	}
}
