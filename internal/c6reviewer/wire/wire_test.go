// target: internal/c6reviewer/wire (package wire_test)
//
// The exact request and the exact job (design, "Emitting"): one POST, a
// JSON body of exactly event, tenant and minute, the bearer token, and
// nothing else; a payload of exactly event and minute; the tenant only
// from the identity in the context, in the job's tenant column. Every byte
// each connection sends is recorded and searched.
package wire_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

var minuteRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}Z$`)

func minuteOf(t time.Time) string { return t.UTC().Truncate(time.Minute).Format("2006-01-02T15:04Z") }

// body decodes a request body strictly: an object of string values only.
func body(t *testing.T, b []byte) map[string]string {
	t.Helper()
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", b, err)
	}
	if dec.More() {
		t.Errorf("body %q has data after the object", b)
	}
	out := map[string]string{}
	for k, v := range raw {
		s, ok := v.(string)
		if !ok {
			t.Errorf("body key %q holds %T, not a string", k, v)
		}
		out[k] = s
	}
	return out
}

// allowedHeaders are the only headers the request may carry, with the
// values each may take ("" means any value, checked elsewhere).
var allowedHeaders = map[string][]string{
	"Host":            {""},
	"Content-Length":  {""},
	"Content-Type":    {"application/json", "application/json; charset=utf-8"},
	"Authorization":   {"Bearer " + fixture.Token},
	"User-Agent":      {"Go-http-client/1.1"},
	"Accept-Encoding": {"gzip"},
	"Connection":      {"close"},
}

func TestTheExactRequest(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{}, 1)
	fixture.Start(t, r.Q)
	before := time.Now()
	if err := fixture.Emit(fixture.Member("alpha"), r.E, events.BookingMade); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	r.Settled(t)
	time.Sleep(100 * time.Millisecond)
	reqs := r.EP.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want exactly 1", len(reqs))
	}
	q := reqs[0]
	if q.Method != http.MethodPost {
		t.Errorf("method %s, want POST", q.Method)
	}
	if q.RequestURI != "/events/in" {
		t.Errorf("request target %q, want exactly the configured path with no query", q.RequestURI)
	}
	if q.Proto != "HTTP/1.1" {
		t.Errorf("protocol %s", q.Proto)
	}
	if q.Host != r.EP.Addr {
		t.Errorf("Host %q, want %q", q.Host, r.EP.Addr)
	}
	for k, vs := range q.Header {
		allowed, ok := allowedHeaders[k]
		if !ok {
			t.Errorf("header %s: %q is not allowed", k, vs)
			continue
		}
		if len(vs) != 1 {
			t.Errorf("header %s sent %d times", k, len(vs))
		}
		if allowed[0] != "" {
			match := false
			for _, a := range allowed {
				match = match || vs[0] == a
			}
			if !match {
				t.Errorf("header %s: %q", k, vs[0])
			}
		}
	}
	if q.Header.Get("Authorization") == "" {
		t.Error("no Authorization header")
	}
	if cl := q.Header.Get("Content-Length"); cl == "" || cl != fmt.Sprint(len(q.Body)) {
		t.Errorf("Content-Length %q for a body of %d bytes (a bounded, non-chunked body)", cl, len(q.Body))
	}
	b := body(t, q.Body)
	if len(b) != 3 {
		t.Errorf("body keys %v, want exactly event, tenant and minute", b)
	}
	if b["event"] != "booking.made" || b["tenant"] != "alpha" {
		t.Errorf("body %v", b)
	}
	if !minuteRe.MatchString(b["minute"]) || (b["minute"] != minuteOf(before) && b["minute"] != minuteOf(after)) {
		t.Errorf("minute %q, want %s rounded down, in UTC", b["minute"], minuteOf(before))
	}
	if len(q.Body) > 128 {
		t.Errorf("body of %d bytes for three short fields", len(q.Body))
	}
	raw := r.EP.Raw()
	if !bytes.HasPrefix(raw, []byte("POST /events/in HTTP/1.1\r\n")) {
		t.Errorf("request line: %q", raw[:min(len(raw), 40)])
	}
	for _, leak := range append(fixture.Leaks, "Remote-", "Cookie", "X-Backbar", "X-Forwarded", "Referer", "Origin") {
		if bytes.Contains(bytes.ToLower(raw), bytes.ToLower([]byte(leak))) {
			t.Errorf("the connection carried %q:\n%s", leak, raw)
		}
	}
	if n := bytes.Count(raw, []byte("alpha")); n != 1 {
		t.Errorf("the tenant appears %d times on the wire, want once (in the body)", n)
	}
	if r.EP.Conns() != 1 {
		t.Errorf("%d connections for one event", r.EP.Conns())
	}
}

// The stored payload is exactly {"event":...,"minute":...}; the tenant is
// in the tenant column; nothing about the person is stored anywhere in
// kit_jobs; the job is Ephemeral, so the payload is emptied once done.
func TestTheExactJob(t *testing.T) {
	r := fixture.NewRig(t, "events: [request.submitted]\n", fixture.Behaviour{}, 1)
	before := time.Now()
	if err := fixture.Emit(fixture.Member("alpha"), r.E, events.RequestSubmitted); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	rows := fixture.Rows(t, r.DB, fixture.Kind)
	if len(rows) != 1 {
		t.Fatalf("%d jobs, want 1", len(rows))
	}
	got := string(rows[0].Payload)
	want1 := `{"event":"request.submitted","minute":"` + minuteOf(before) + `"}`
	want2 := `{"event":"request.submitted","minute":"` + minuteOf(after) + `"}`
	if got != want1 && got != want2 {
		t.Errorf("payload %s, want exactly %s", got, want1)
	}
	if !rows[0].Tenant.Valid || rows[0].Tenant.String != "alpha" {
		t.Errorf("tenant column %v, want alpha", rows[0].Tenant)
	}
	dump := fixture.RawDump(t, r.DB)
	for _, leak := range fixture.Leaks {
		if strings.Contains(dump, leak) {
			t.Errorf("kit_jobs holds %q", leak)
		}
	}
	fixture.Start(t, r.Q)
	rows = r.Settled(t)
	if rows[0].State != "done" || len(rows[0].Payload) != 0 || rows[0].LastError.Valid {
		t.Errorf("after sending: state %s, payload %q, last_error %v; want done, emptied (Ephemeral), none", rows[0].State, rows[0].Payload, rows[0].LastError)
	}
}

// The minute is rounded down and in UTC whatever the local zone, including
// zones whose offset is not a whole hour. Each zone runs in a child
// process with TZ set, since changing time.Local while the queue runs is a
// data race.
func TestMinuteIsUTCWhateverTheLocalZone(t *testing.T) {
	if os.Getenv("C6_ZONE_CHILD") == "1" {
		r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{}, 1)
		before := time.Now()
		_ = fixture.Emit(fixture.Member("alpha"), r.E, events.BookingMade)
		after := time.Now()
		fixture.Start(t, r.Q)
		r.Settled(t)
		reqs := r.EP.Requests()
		if len(reqs) != 1 {
			t.Fatalf("%s: %d requests", time.Local, len(reqs))
		}
		m := body(t, reqs[0].Body)["minute"]
		if m != minuteOf(before) && m != minuteOf(after) {
			t.Errorf("%s: minute %q, want %q", time.Local, m, minuteOf(before))
		}
		return
	}
	for _, zone := range []string{"Asia/Kolkata", "Pacific/Chatham", "America/St_Johns", "Australia/Eucla"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMinuteIsUTCWhateverTheLocalZone$", "-test.count=1")
		cmd.Env = append(os.Environ(), "C6_ZONE_CHILD=1", "TZ="+zone)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("TZ=%s:\n%s", zone, out)
		}
	}
}

// With no identity, no tenant, or a value that is not a tenant identifier,
// Emit returns nil and nothing is enqueued or sent. A tenant placed in the
// context any way other than gateway.WithIdentity is never read.
func TestNoValidTenantSendsNothing(t *testing.T) {
	type ctxKey struct{}
	type tenantKey string
	ctxs := map[string]context.Context{
		"no identity": context.Background(),
		"no tenant":   gateway.WithIdentity(context.Background(), gateway.Identity{Email: "a@example.org", Roles: []string{"user"}}),
		//lint:ignore SA1029 the test forges context keys on purpose
		"a string key": context.WithValue(context.Background(), "tenant", "alpha"), //nolint:staticcheck // deliberate
		//lint:ignore SA1029 the test forges context keys on purpose
		"the header's name": context.WithValue(context.Background(), gateway.HeaderTenant, "alpha"), //nolint:staticcheck
		"a look-alike key":  context.WithValue(context.Background(), ctxKey{}, gateway.Identity{Tenant: "alpha"}),
		"a typed key":       context.WithValue(context.Background(), tenantKey("tenant"), "alpha"),
		"a *Identity":       context.WithValue(context.Background(), ctxKey{}, &gateway.Identity{Tenant: "alpha"}),
	}
	for _, bad := range []string{"Alpha", "ALPHA", "1abc", "inf", "nan", "infinity", "a b", "a/b", "a.b", "alpha\n", " alpha", "-alpha", strings.Repeat("a", 65), "alph\u0430", "alpha\x1f"} {
		ctxs[fmt.Sprintf("tenant %q", bad)] = fixture.Member(bad)
	}
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{}, 1)
	fixture.Start(t, r.Q)
	for why, ctx := range ctxs {
		if err := fixture.Emit(ctx, r.E, events.BookingMade); err != nil {
			t.Errorf("%s: Emit returned %v, want nil", why, err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if rows := fixture.Rows(t, r.DB, fixture.Kind); len(rows) != 0 {
		t.Errorf("%d jobs enqueued without a valid tenant", len(rows))
	}
	if n := len(r.EP.Requests()); n != 0 {
		t.Errorf("%d requests sent without a valid tenant", n)
	}
}

// Many tenants at once, on four workers: each request names the tenant
// whose request emitted it, and each tenant's count is exact.
func TestNoCrossTenant(t *testing.T) {
	r := fixture.NewRig(t, fixture.AllEvents, fixture.Behaviour{}, 4)
	fixture.Start(t, r.Q)
	want := map[string]int{}
	names := []events.Name{events.BookingMade, events.BookingCancelled, events.RequestSubmitted, events.RequestResolved, events.AccessRefused}
	for i := range 60 {
		tenant := fmt.Sprintf("ws-%02d", i%12)
		want[tenant+"/"+fmt.Sprint(i%5)]++
		if err := fixture.Emit(fixture.Member(tenant), r.E, names[i%5]); err != nil {
			t.Fatal(err)
		}
	}
	r.Settled(t)
	fixture.Eventually(t, 5*time.Second, "60 requests", func() bool { return len(r.EP.Requests()) == 60 })
	wire := map[string]int{"booking.made": 0, "booking.cancelled": 1, "request.submitted": 2, "request.resolved": 3, "access.refused": 4}
	got := map[string]int{}
	for _, q := range r.EP.Requests() {
		b := body(t, q.Body)
		got[b["tenant"]+"/"+fmt.Sprint(wire[b["event"]])]++
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s: sent %d, emitted %d", k, got[k], n)
		}
	}
	if len(got) != len(want) {
		t.Errorf("sent combinations %v, emitted %v", got, want)
	}
}

// The endpoint's cookies are never stored or sent back.
func TestNoCookies(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{SetCookie: "sid=front-desk-cookie; Path=/"}, 1)
	fixture.Start(t, r.Q)
	// Three tenants: one event of each name is queued for a tenant in a
	// minute (TestOneTenantCannotFloodTheQueue).
	for _, tn := range []string{"alpha", "beta", "gamma"} {
		_ = fixture.Emit(fixture.Member(tn), r.E, events.BookingMade)
		r.Settled(t)
	}
	fixture.Eventually(t, 5*time.Second, "3 requests", func() bool { return len(r.EP.Requests()) == 3 })
	for i, q := range r.EP.Requests() {
		if c := q.Header.Values("Cookie"); len(c) != 0 {
			t.Errorf("request %d sent Cookie %q", i, c)
		}
	}
	if bytes.Contains(r.EP.Raw(), []byte("front-desk-cookie")) {
		t.Error("the endpoint's cookie came back")
	}
}

// The app shares its queue with the kit, so app code can enqueue a
// kit.event job itself with any payload. Whatever it enqueues, a request
// sent carries only a declared wire name, the job's own tenant and a
// minute of the right shape, and nothing else.
func TestForgedJobsCannotCarryText(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{}, 1)
	now := minuteOf(time.Now())
	forged := []string{
		`{"event":"booking.made","minute":"` + now + `","note":"Alice booked the red dinghy"}`,
		`{"event":"booking.made","minute":"` + now + `","tenant":"beta"}`,
		`{"event":"Alice booked the red dinghy","minute":"` + now + `"}`,
		`{"event":"access.refused","minute":"` + now + `"}`,
		`{"event":"visit.started","minute":"` + now + `"}`,
		`{"event":"booking.made","minute":"` + now + ` Alice"}`,
		`{"event":"booking.made","minute":"2026-12-07T10:00:59Z"}`,
		`{"event":"booking.made","minute":"Alice"}`,
		`{"event":"booking.made","event":"Alice booked","minute":"` + now + `"}`,
		`{"event":"booking.made","minute":"` + now + `","minute":"Alice"}`,
		`{"event":["booking.made","Alice"],"minute":"` + now + `"}`,
		`{"Event":"booking.made","minute":"` + now + `","EVENT":"Alice"}`,
		`["booking.made","` + now + `","Alice"]`,
		`{"event":"booking.made","minute":"` + now + `"}Alice`,
		`{"event":"booking.made\u0000Alice","minute":"` + now + `"}`,
		`not json Alice`,
		``,
	}
	for _, p := range forged {
		if _, _, err := r.Q.Enqueue(fixture.Member("alpha"), fixture.Kind, []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	// And a well-formed one with no tenant at all.
	if _, _, err := r.Q.Enqueue(context.Background(), fixture.Kind, []byte(`{"event":"booking.made","minute":"`+now+`"}`)); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, r.Q)
	rows := r.Settled(t)
	for _, x := range rows {
		if x.State != "done" {
			t.Errorf("forged job %d ended %s, want done (dropped, not retried or failed)", x.ID, x.State)
		}
	}
	time.Sleep(100 * time.Millisecond)
	for _, q := range r.EP.Requests() {
		b := body(t, q.Body)
		if len(b) != 3 || b["event"] != "booking.made" || b["tenant"] != "alpha" || !minuteRe.MatchString(b["minute"]) {
			t.Errorf("a forged job sent %s", q.Body)
		}
		if bytes.Contains(q.Body, []byte("Alice")) || bytes.Contains(q.Body, []byte("beta")) {
			t.Errorf("free text reached the endpoint: %s", q.Body)
		}
	}
	if bytes.Contains(r.EP.Raw(), []byte("Alice")) {
		t.Error("free text reached the endpoint")
	}
}

// A forged job's minute can be any well-shaped time. The noticeboard shows
// the minute as when something happened, so a minute far from now should
// not be sent (finding: minute bound). The design does not say; this test
// fails until it does.
func TestForgedMinuteIsBounded(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{}, 1)
	for _, m := range []string{"2001-01-01T00:00Z", "9999-12-31T23:59Z", minuteOf(time.Now().Add(48 * time.Hour))} {
		_, _, _ = r.Q.Enqueue(fixture.Member("alpha"), fixture.Kind, []byte(`{"event":"booking.made","minute":"`+m+`"}`))
	}
	fixture.Start(t, r.Q)
	r.Settled(t)
	for _, q := range r.EP.Requests() {
		t.Errorf("a forged minute far from now was sent: %s", q.Body)
	}
}

// Emitting inside a job handler: the queue's identity names only the
// tenant (no person, no Reader). The design takes the tenant "only from
// gateway.From(ctx)", so the event is sent with the job's tenant. If the
// builder decides instead to require a verified Reader, this test records
// the change (finding: emitting from a job).
func TestEmitFromAJobUsesTheJobTenant(t *testing.T) {
	r := fixture.NewRig(t, "events: [request.resolved]\n", fixture.Behaviour{}, 2)
	r.Q.Handle("app.resolve", func(ctx context.Context, _ jobsJob) error {
		return fixture.Emit(ctx, r.E, events.RequestResolved)
	})
	if _, _, err := r.Q.Enqueue(fixture.Member("gamma"), "app.resolve", nil); err != nil {
		t.Fatal(err)
	}
	fixture.Start(t, r.Q)
	fixture.Eventually(t, 10*time.Second, "the event from the job", func() bool { return len(r.EP.Requests()) == 1 })
	if b := body(t, r.EP.Requests()[0].Body); b["tenant"] != "gamma" {
		t.Errorf("tenant %q, want gamma", b["tenant"])
	}
}
