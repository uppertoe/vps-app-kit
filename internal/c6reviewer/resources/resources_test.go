// target: internal/c6reviewer/resources (package resources_test)
//
// The addendum (owner's decision, option B): a noticeboard line may name a
// resource from a fixed list. app.yaml maps key to word; EmitFor and
// EmitForTx take a KEY; an undeclared key is dropped to no resource and
// the event still goes; the payload and the wire carry the key only, never
// the word, and omit the field when there is none; the handler drops a
// queued event whose key is not declared.
//
// The key is a plain string, so the defence against visitor text is the
// declared map alone. These tests pass visitor text in every place an app
// might take it from: a booking note, a request title, a resource name a
// visitor edited, a word instead of a key.
package resources_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

// resYAML declares two resources whose words hold text no key matches.
const resYAML = "events: [booking.made, request.submitted]\n" +
	"resources:\n  dinghy: a dinghy\n  clubroom: the clubroom\n  boat_shed: the WORD-ONLY shed\n"

// visitorText is text a visitor chose. None of it is a declared key.
var visitorText = []string{
	"",
	"Dinghy",
	"DINGHY",
	"dinghy ",
	" dinghy",
	"dinghy\n",
	"dinghy\x00",
	"dinghy\u200b",
	"dınghy", // dotless i
	"dіnghy", // Cyrillic i
	"dinghy;clubroom",
	"dinghy,clubroom",
	"a dinghy",           // the word, not the key
	"the WORD-ONLY shed", // another word
	"Boat_shed",          // a case variant
	"kayak",              // key-shaped, declared nowhere
	"Alice's note: please leave the red dinghy by the ramp", // a booking note
	"VISITOR-TITLE Broken rudder on boat 3",                 // a request title
	"VISITOR-RENAMED Alice's Dinghy",                        // a resource a visitor renamed
	`dinghy","note":"VISITOR-INJECTED`,                      // JSON injection
	"<script>VISITOR-MARKUP</script>",
	strings.Repeat("d", 32),
	strings.Repeat("d", 4096),
}

func strictBody(t *testing.T, b []byte) map[string]string {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("%q: %v", b, err)
	}
	out := map[string]string{}
	for k, v := range raw {
		s, ok := v.(string)
		if !ok {
			t.Errorf("key %q holds %T", k, v)
		}
		out[k] = s
	}
	return out
}

func newRig(t *testing.T) *fixture.Rig {
	t.Helper()
	return fixture.NewRig(t, resYAML, fixture.Behaviour{}, 1)
}

// The manifest keeps the map exactly as declared.
func TestResourcesParsed(t *testing.T) {
	m := fixture.TenantedWith(t, resYAML)
	want := map[string]string{"dinghy": "a dinghy", "clubroom": "the clubroom", "boat_shed": "the WORD-ONLY shed"}
	got := fixture.Resources(m)
	if len(got) != len(want) {
		t.Fatalf("resources %v", got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %q, want %q", k, got[k], w)
		}
	}
}

// A declared key travels as the key: three payload keys, four on the wire,
// and the word appears nowhere, in kit_jobs or on the connection.
func TestDeclaredKeySentAsKeyNeverWord(t *testing.T) {
	r := newRig(t)
	if err := fixture.EmitFor(fixture.Member("alpha"), r.E, events.BookingMade, "boat_shed"); err != nil {
		t.Fatal(err)
	}
	rows := fixture.Rows(t, r.DB, fixture.Kind)
	if len(rows) != 1 {
		t.Fatalf("%d jobs", len(rows))
	}
	p := strictBody(t, rows[0].Payload)
	if len(p) != 3 || p["event"] != "booking.made" || p["resource"] != "boat_shed" {
		t.Errorf("payload %s, want event, minute and resource=boat_shed only", rows[0].Payload)
	}
	if strings.Contains(fixture.RawDump(t, r.DB), "WORD-ONLY") {
		t.Error("the word is stored in kit_jobs")
	}
	fixture.Start(t, r.Q)
	r.Settled(t)
	fixture.Eventually(t, 5*time.Second, "the request", func() bool { return len(r.EP.Requests()) == 1 })
	b := strictBody(t, r.EP.Requests()[0].Body)
	if len(b) != 4 || b["resource"] != "boat_shed" || b["tenant"] != "alpha" || b["event"] != "booking.made" {
		t.Errorf("body %v, want event, tenant, minute and resource=boat_shed", b)
	}
	if bytes.Contains(r.EP.Raw(), []byte("WORD-ONLY")) {
		t.Error("the word reached the wire")
	}
}

// Every piece of visitor text, passed as the key, is dropped to no
// resource: EmitFor returns nil, the event is still sent, without a
// resource field, and the text is nowhere in kit_jobs, on the wire or in
// any log.
func TestVisitorTextDroppedToNoResource(t *testing.T) {
	lb := fixture.CaptureDefaultLog(t)
	r := newRig(t)
	for _, text := range visitorText {
		if err := fixture.EmitFor(fixture.Member("alpha"), r.E, events.RequestSubmitted, text); err != nil {
			t.Errorf("EmitFor(%q) returned %v; an undeclared key is dropped, not refused", text, err)
		}
	}
	// Every text drops to no resource, and one event of each name and
	// resource is queued for a tenant in a minute
	// (TestOneTenantCannotFloodTheQueue), so the emits make one job.
	rows := fixture.Rows(t, r.DB, fixture.Kind)
	if len(rows) != 1 {
		t.Errorf("%d jobs for %d emits: the event must still be sent, once", len(rows), len(visitorText))
	}
	for _, x := range rows {
		if p := strictBody(t, x.Payload); len(p) != 2 {
			t.Errorf("payload %q: want event and minute only, the resource field omitted", x.Payload)
		}
	}
	dump := fixture.RawDump(t, r.DB)
	fixture.Start(t, r.Q)
	r.Settled(t)
	fixture.Eventually(t, 10*time.Second, "the request", func() bool { return len(r.EP.Requests()) == 1 })
	for _, q := range r.EP.Requests() {
		b := strictBody(t, q.Body)
		if _, has := b["resource"]; has || len(b) != 3 {
			t.Errorf("body %s: want no resource field", q.Body)
		}
	}
	raw := string(r.EP.Raw())
	logs := lb.String() + r.QueueLog.String()
	for _, mark := range []string{"VISITOR-", "Alice", "please leave", "WORD-ONLY", "dddddddd", "Dinghy", "DINGHY", "a dinghy", "kayak"} {
		for where, s := range map[string]string{"kit_jobs": dump, "the wire": raw, "the log": logs} {
			if strings.Contains(s, mark) {
				t.Errorf("%q reached %s", mark, where)
			}
		}
	}
}

// Emit is EmitFor with no key: no resource field, even when resources are
// declared.
func TestEmitCarriesNoResource(t *testing.T) {
	r := newRig(t)
	_ = fixture.Emit(fixture.Member("alpha"), r.E, events.BookingMade)
	rows := fixture.Rows(t, r.DB, fixture.Kind)
	if len(rows) != 1 || bytes.Contains(rows[0].Payload, []byte("resource")) {
		t.Errorf("Emit stored %+v", rows)
	}
}

// An app with events but no resources: every key is dropped.
func TestNoResourcesDeclaredDropsEveryKey(t *testing.T) {
	r := fixture.NewRig(t, "events: [booking.made]\n", fixture.Behaviour{}, 1)
	for _, k := range []string{"dinghy", "clubroom", "a"} {
		_ = fixture.EmitFor(fixture.Member("alpha"), r.E, events.BookingMade, k)
	}
	for _, x := range fixture.Rows(t, r.DB, fixture.Kind) {
		if bytes.Contains(x.Payload, []byte("resource")) {
			t.Errorf("payload %s with no resources declared", x.Payload)
		}
	}
}

// The addendum's other refusals still hold with a key: an undeclared Name
// is refused, and no valid tenant sends nothing.
func TestKeyDoesNotBypassNameOrTenant(t *testing.T) {
	r := newRig(t)
	if err := fixture.EmitFor(fixture.Member("alpha"), r.E, events.AccessRefused, "dinghy"); err == nil {
		t.Error("EmitFor accepted an undeclared Name because the key was declared")
	}
	if err := fixture.EmitFor(fixture.Member("alpha"), r.E, events.Name{}, "dinghy"); err == nil {
		t.Error("EmitFor accepted the zero Name")
	}
	_ = fixture.EmitFor(context.Background(), r.E, events.BookingMade, "dinghy")
	_ = fixture.EmitFor(fixture.Member("Bad Tenant"), r.E, events.BookingMade, "dinghy")
	if n := len(fixture.Rows(t, r.DB, fixture.Kind)); n != 0 {
		t.Errorf("%d jobs", n)
	}
}

// EmitForTx: the job exists only if the transaction commits, a rolled-back
// write sends nothing, and the key rules are the same.
func TestEmitForTx(t *testing.T) {
	r := newRig(t)
	ctx := fixture.Member("alpha")
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.EmitForTx(ctx, r.E, tx, events.BookingMade, "dinghy"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := len(fixture.Rows(t, r.DB, fixture.Kind)); n != 0 {
		t.Errorf("a rolled-back transaction left %d event jobs", n)
	}
	tx, _ = r.DB.BeginTx(ctx, nil)
	_ = fixture.EmitForTx(ctx, r.E, tx, events.BookingMade, "dinghy")
	_ = fixture.EmitForTx(ctx, r.E, tx, events.BookingMade, "VISITOR-TX note")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rows := fixture.Rows(t, r.DB, fixture.Kind)
	if len(rows) != 2 {
		t.Fatalf("%d jobs after commit, want 2", len(rows))
	}
	if p := strictBody(t, rows[0].Payload); p["resource"] != "dinghy" {
		t.Errorf("first payload %s", rows[0].Payload)
	}
	if p := strictBody(t, rows[1].Payload); len(p) != 2 {
		t.Errorf("second payload %s, want the visitor's text dropped", rows[1].Payload)
	}
	if rows[0].Tenant.String != "alpha" {
		t.Errorf("tenant %v", rows[0].Tenant)
	}
}

// Forged queued payloads: the handler drops the whole event when the key
// is not declared, and never sends an empty or non-string resource.
func TestForgedResourceKeysDropped(t *testing.T) {
	r := newRig(t)
	now := time.Now().UTC().Truncate(time.Minute).Format("2006-01-02T15:04Z")
	pl := func(res string) string {
		return `{"event":"booking.made","minute":"` + now + `","resource":` + res + `}`
	}
	forged := []string{
		pl(`"VISITOR-FORGED red dinghy"`),
		pl(`"a dinghy"`),
		pl(`"Dinghy"`),
		pl(`"kayak"`),
		pl(`"dinghy\u0000VISITOR"`),
		pl(`""`),
		pl(`3`),
		pl(`["dinghy","VISITOR-LIST"]`),
		pl(`{"key":"dinghy","word":"VISITOR-OBJ"}`),
		pl(`null`),
		`{"event":"booking.made","minute":"` + now + `","resource":"dinghy","resource":"VISITOR-DUP"}`,
		`{"event":"booking.made","minute":"` + now + `","resource":"VISITOR-DUP","resource":"dinghy"}`,
		`{"event":"booking.made","minute":"` + now + `","Resource":"VISITOR-CASE"}`,
	}
	for _, p := range forged {
		if _, _, err := r.Q.Enqueue(fixture.Member("alpha"), fixture.Kind, []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	fixture.Start(t, r.Q)
	for _, x := range r.Settled(t) {
		if x.State != "done" {
			t.Errorf("forged job ended %s", x.State)
		}
	}
	time.Sleep(100 * time.Millisecond)
	for _, q := range r.EP.Requests() {
		b := strictBody(t, q.Body)
		if res, has := b["resource"]; has && res != "dinghy" {
			t.Errorf("forged resource sent: %s", q.Body)
		}
		if len(b) > 4 {
			t.Errorf("extra fields sent: %s", q.Body)
		}
	}
	if bytes.Contains(r.EP.Raw(), []byte("VISITOR")) || bytes.Contains(r.EP.Raw(), []byte(`"resource":""`)) {
		t.Errorf("forged text or an empty resource reached the wire:\n%s", r.EP.Raw())
	}
}

// --- The manifest's rules for resources. ---

func parse(res string) error {
	_, err := fixture.ParseYAML(fixture.Head + fixture.Tenancy + fixture.Records + "events: [booking.made]\n" + res)
	return err
}

func TestGoodResourcesAccepted(t *testing.T) {
	var many strings.Builder
	many.WriteString("resources:\n")
	for i := range 32 {
		fmt.Fprintf(&many, "  r%d: resource %d\n", i, i)
	}
	for _, res := range []string{
		"resources: {dinghy: a dinghy, clubroom: the clubroom}\n",
		"resources:\n  a: x\n",
		"resources:\n  " + "a" + strings.Repeat("b", 31) + ": a long key\n",
		"resources:\n  dinghy: " + strings.Repeat("w", 40) + "\n",
		"resources:\n  dinghy: the club's dinghy (No. 3)\n",
		"resources:\n  cafe: the café\n",
		many.String(),
	} {
		if err := parse(res); err != nil {
			t.Errorf("refused %q: %v", res, err)
		}
	}
}

func TestBadResourceKeysRefused(t *testing.T) {
	for _, k := range []string{
		"Dinghy", "DINGHY", "1dinghy", "_dinghy", "boat-shed", "boat.shed", "boat shed",
		"a" + strings.Repeat("b", 32), `""`, `"dinghy "`, `"dınghy"`, `"dinghy\n"`, "123",
	} {
		if err := parse("resources:\n  " + k + ": a dinghy\n"); err == nil {
			t.Errorf("accepted key %s", k)
		}
	}
}

// yaml.v3 drops a null key from a map[string]string without an error, so
// "~: a dinghy" parses as no resource at all. A key that is not a key
// should be refused, not dropped (finding: YAML nulls, as for events).
func TestNullResourceKeyRefused(t *testing.T) {
	for _, res := range []string{"resources:\n  ~: a dinghy\n", "resources:\n  null: a dinghy\n  dinghy: a dinghy\n"} {
		if err := parse(res); err == nil {
			t.Errorf("accepted %q, dropping the null key", res)
		}
	}
}

func TestBadResourceWordsRefused(t *testing.T) {
	for why, w := range map[string]string{
		"empty":                  `""`,
		"null":                   "~",
		"spaces only":            `"   "`,
		"41 characters":          strings.Repeat("w", 41),
		"open brace":             `"a {dinghy"`,
		"close brace":            `"a dinghy}"`,
		"template":               `"{{.Tenant}}"`,
		"less than":              `"a <b>dinghy"`,
		"greater than":           `"a dinghy>"`,
		"ampersand":              `"sail &amp; row"`,
		"double quote":           `"a \"dinghy\""`,
		"backtick":               "\"a `dinghy`\"",
		"line feed":              `"a\ndinghy"`,
		"carriage return":        `"a\rdinghy"`,
		"tab":                    `"a\tdinghy"`,
		"NUL":                    `"a\u0000dinghy"`,
		"escape":                 `"a\u001bdinghy"`,
		"DEL":                    `"a\u007fdinghy"`,
		"C1 control":             `"a\u0085dinghy"`,
		"line separator":         `"a dinghy"`,
		"paragraph separator":    `"a dinghy"`,
		"right-to-left override": `"a\u202edinghy"`,
		"zero-width space":       `"a\u200bdinghy"`,
		"block scalar":           "|\n    a\n    dinghy",
		"a list":                 "[a, dinghy]",
		"a map":                  "{a: dinghy}",
	} {
		if err := parse("resources:\n  dinghy: " + w + "\n"); err == nil {
			t.Errorf("accepted a word with %s", why)
		}
	}
}

func TestResourceStructureRefused(t *testing.T) {
	var many strings.Builder
	many.WriteString("resources:\n")
	for i := range 33 {
		fmt.Fprintf(&many, "  r%d: resource %d\n", i, i)
	}
	for why, body := range map[string]string{
		"33 resources":   fixture.Head + fixture.Tenancy + fixture.Records + "events: [booking.made]\n" + many.String(),
		"no events":      fixture.Head + fixture.Tenancy + fixture.Records + "resources: {dinghy: a dinghy}\n",
		"no tenancy":     fixture.Head + fixture.RecordsPlain + "events: [booking.made]\nresources: {dinghy: a dinghy}\n",
		"a repeated key": fixture.Head + fixture.Tenancy + fixture.Records + "events: [booking.made]\nresources:\n  dinghy: a dinghy\n  dinghy: the dinghy\n",
		"a list":         fixture.Head + fixture.Tenancy + fixture.Records + "events: [booking.made]\nresources: [dinghy, clubroom]\n",
		"a scalar":       fixture.Head + fixture.Tenancy + fixture.Records + "events: [booking.made]\nresources: dinghy\n",
	} {
		if _, err := fixture.ParseYAML(body); err == nil {
			t.Errorf("accepted resources with %s", why)
		}
	}
}

// events.New checks the resources again: a map changed after parsing, or
// built by hand, is refused as Parse would refuse it.
func TestNewDoesNotTrustUncheckedResources(t *testing.T) {
	ep := fixture.NewEndpoint(t, fixture.Behaviour{})
	for why, res := range map[string]map[string]string{
		"a word with markup":  {"dinghy": "<b>VISITOR</b>"},
		"a word with a brace": {"dinghy": "{{.Tenant}}"},
		"a line break":        {"dinghy": "a\ndinghy"},
		"a bad key":           {"Bad Key": "a dinghy"},
		"an empty word":       {"dinghy": ""},
		"a long word":         {"dinghy": strings.Repeat("w", 41)},
	} {
		m := fixture.TenantedWith(t, "events: [booking.made]\n")
		fixture.SetResources(m, res)
		q, _ := fixture.NewQueue(t, fixture.OpenDB(t), 1)
		if _, err := fixture.New(q, m, fixture.Options(ep.URL, fixture.Token)); err == nil {
			t.Errorf("events.New accepted resources with %s", why)
		}
	}
	many := map[string]string{}
	for i := range 33 {
		many[fmt.Sprintf("r%d", i)] = "a word"
	}
	m := fixture.TenantedWith(t, "events: [booking.made]\n")
	fixture.SetResources(m, many)
	q, _ := fixture.NewQueue(t, fixture.OpenDB(t), 1)
	if _, err := fixture.New(q, m, fixture.Options(ep.URL, fixture.Token)); err == nil {
		t.Error("events.New accepted 33 resources")
	}
}

// A resource word added to the parsed map after events.New does not
// widen what is sent: the emitter keeps its own copy of the keys.
func TestKeysFixedAtNew(t *testing.T) {
	db := fixture.OpenDB(t)
	q, _ := fixture.NewQueue(t, db, 1)
	ep := fixture.NewEndpoint(t, fixture.Behaviour{})
	m := fixture.TenantedWith(t, resYAML)
	e, err := fixture.New(q, m, fixture.Options(ep.URL, fixture.Token))
	if err != nil {
		t.Fatal(err)
	}
	fixture.Resources(m)["visitor_added"] = "VISITOR-LATE"
	_ = fixture.EmitFor(fixture.Member("alpha"), e, events.BookingMade, "visitor_added")
	for _, x := range fixture.Rows(t, db, fixture.Kind) {
		if bytes.Contains(x.Payload, []byte("visitor_added")) {
			t.Errorf("a key added after New was sent: %s", x.Payload)
		}
	}
}
