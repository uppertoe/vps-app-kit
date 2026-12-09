package declaration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/provisional"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/webhook"
)

const appYAML = `name: notes
title: Notes
subdomain: notes
data_class: personal
outbound:
  - host: Api.Example.org
    purpose: lookups
    data: a search term
  - host: a.example.org
    purpose: more lookups
    data: a search term
email:
  smtp_host: email-smtp.example.org
  purpose: reminders
  data: the person's address
roles:
  - name: admin
    label: Administrator
  - name: emergency
    label: Emergency card
    card: true
card_pages:
  - path: /board
    label: The board
members: [registrars, consultants]
`

func ok(w http.ResponseWriter, _ *http.Request) {}

// replay is a webhook.Replay that is never consulted: no delivery is sent.
type replay struct{}

func (replay) Claim(context.Context, string, time.Duration) (webhook.Claim, error) {
	return webhook.Claimed, nil
}
func (replay) Complete(context.Context, string, time.Time) error { return nil }
func (replay) Release(context.Context, string) error             { return nil }

func build(t *testing.T) (*manifest.Manifest, *router.Router) {
	t.Helper()
	m, err := manifest.Parse([]byte(appYAML))
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: "https://notes.example.org"})
	rt.HandleFunc("GET /{$}", access.Public("the landing page"), ok)
	rt.HandleFunc("GET /static/", access.Public("stylesheets & scripts"), ok)
	rt.Handle("POST /hooks/github", access.Webhook("GitHub"),
		webhook.Handler(webhook.NewGitHub([]byte("0123456789abcdef0123456789abcdef")), replay{}, webhook.Options{},
			func(http.ResponseWriter, *http.Request, []byte) {}))
	rt.HandleFunc("GET /board", access.UserOrNetwork(), ok)
	rt.HandleFunc("GET /ward/{id}", access.CardRole("emergency"), ok)
	rt.HandleFunc("GET /notes/", access.Role("user"), ok)
	rt.HandleFunc("POST /admin/settings", access.Role("admin"), ok)
	return m, rt
}

// inAppRoot runs the rest of the test from an empty app root: a directory
// that holds an app.yaml and no provisional decision.
func inAppRoot(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("app.yaml", []byte(appYAML), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuild(t *testing.T) {
	m, rt := build(t)
	inAppRoot(t)
	d, err := Build(m, rt)
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.JSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"card_pages":["/board"],"card_roles":["emergency"],"data_class":"personal","hard_unconfirmed":[],` +
		`"members":["consultants","registrars"],"name":"notes","network":["/board","/ward/*"],` +
		`"outbound":["a.example.org","api.example.org"],` +
		`"public":[{"path":"/","reason":"the landing page"},{"path":"/healthz","reason":"container health check"},` +
		`{"path":"/static","reason":"stylesheets & scripts"},{"path":"/static/*","reason":"stylesheets & scripts"}],` +
		`"roles":["admin"],"schema":1,"smtp":"email-smtp.example.org",` +
		`"webhooks":[{"path":"/hooks/github","reason":"GitHub"}]}` + "\n"
	if string(b) != want {
		t.Fatalf("declaration differs:\n got %s\nwant %s", b, want)
	}
	if bytes.Count(b, []byte("\n")) != 1 {
		t.Fatal("the declaration must be one line")
	}
}

// Two builds of one app give the same bytes, whatever order the routes and
// hosts were declared in, so the label never differs between builds.
func TestDeterministic(t *testing.T) {
	m, rt := build(t)
	d1, _ := Build(m, rt)
	b1, _ := d1.JSON()
	m.Outbound[0], m.Outbound[1] = m.Outbound[1], m.Outbound[0]
	m.Members[0], m.Members[1] = m.Members[1], m.Members[0]
	d2, _ := Build(m, rt)
	b2, _ := d2.JSON()
	if !bytes.Equal(b1, b2) {
		t.Fatalf("two builds differ:\n%s\n%s", b1, b2)
	}
}

// An app with nothing to declare still writes every field, with empty lists
// rather than null, so a server reads one shape.
func TestEmptyListsNotNull(t *testing.T) {
	inAppRoot(t)
	m, err := manifest.Parse([]byte("name: plain\ntitle: Plain\nsubdomain: plain\ndata_class: none\n"))
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: "https://plain.example.org"})
	rt.HandleFunc("GET /{$}", access.Public("the only page"), ok)
	d, err := Build(m, rt)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := d.JSON()
	if strings.Contains(string(b), "null") {
		t.Fatalf("a field was written as null: %s", b)
	}
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if len(back) != 13 {
		t.Fatalf("expected 13 fields, got %d: %s", len(back), b)
	}
}

// A declaration is refused for an app whose snippet could not be generated.
func TestRefusesAnInconsistentApp(t *testing.T) {
	m, rt := build(t)
	rt.HandleFunc("GET /secret", access.Role("auditor"), ok)
	if _, err := Build(m, rt); err == nil || !strings.Contains(err.Error(), "auditor") {
		t.Fatalf("expected a refusal naming the undeclared role, got %v", err)
	}
}

func TestTooLarge(t *testing.T) {
	d := Declaration{Name: strings.Repeat("x", MaxBytes)}
	if _, err := d.JSON(); err == nil {
		t.Fatal("an oversized declaration was written")
	}
}

// Run from an app's root with a hard-to-undo decision still provisional, the
// declaration lists it, so that a server refuses the image. Once the marker
// is gone the field is left out, and the declaration is the same as one
// built before the field existed.
func TestHardUnconfirmed(t *testing.T) {
	m, rt := build(t)
	dir := t.TempDir()
	t.Chdir(dir)
	write := func(rel, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rel, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("app.yaml", appYAML+"# provisional: HARD: nothing leaves the server\n#   that the brief does not require\n")
	write("design-docs/_index.md", "## Decisions\n\n2. provisional: an ordinary guess\n5. provisional: HARD: personal, because the app keeps names\n")
	write("testdata/x.md", "provisional: HARD: an example, never read\n")
	write("AGENTS.md", "Mark the line `provisional: HARD:` in the log.\n")
	d, err := Build(m, rt)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"app.yaml: nothing leaves the server that the brief does not require",
		"design-docs/_index.md: personal, because the app keeps names",
	}
	if strings.Join(d.HardUnconfirmed, "|") != strings.Join(want, "|") {
		t.Fatalf("HardUnconfirmed = %q, want %q", d.HardUnconfirmed, want)
	}
	b, _ := d.JSON()
	if !bytes.Contains(b, []byte(`"hard_unconfirmed":["app.yaml: nothing leaves`)) {
		t.Fatalf("the JSON lacks the field: %s", b)
	}

	write("app.yaml", appYAML)
	write("design-docs/_index.md", "## Decisions\n\n5. personal, because the app keeps names\n")
	d, _ = Build(m, rt)
	b, _ = d.JSON()
	if !bytes.Contains(b, []byte(`"hard_unconfirmed":[]`)) {
		t.Fatalf("the field must be written as [] with nothing waiting: %s", b)
	}

	// BuildIn reads the root it is given, whatever the working directory.
	t.Chdir(t.TempDir())
	write("app.yaml", appYAML)
	d, err = BuildIn(dir, m, rt)
	if err != nil || len(d.HardUnconfirmed) != 0 {
		t.Fatalf("BuildIn(dir) = %q, %v", d.HardUnconfirmed, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(appYAML+"# provisional: HARD: health\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d, _ = BuildIn(dir, m, rt); strings.Join(d.HardUnconfirmed, "|") != "app.yaml: health" {
		t.Fatalf("BuildIn(dir) = %q", d.HardUnconfirmed)
	}
	if _, err := BuildIn(t.TempDir(), m, rt); err == nil {
		t.Fatal("BuildIn accepted a directory with no app.yaml")
	}
}

// Outside an app's root, such as in a library's own tests, Build reads no
// files and writes null, which a server refuses, so that a declaration built
// from the wrong directory never reads as one with nothing waiting.
func TestHardUnconfirmedOnlyInAppRoot(t *testing.T) {
	m, rt := build(t)
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile("notes.md", []byte("provisional: HARD: not an app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, _ := Build(m, rt)
	b, _ := d.JSON()
	if d.HardUnconfirmed != nil || !bytes.Contains(b, []byte(`"hard_unconfirmed":null`)) {
		t.Fatalf("HardUnconfirmed = %q outside an app root: %s", d.HardUnconfirmed, b)
	}
}

// The list stays within what a server reads: at most MaxUnconfirmed items of
// at most MaxUnconfirmedText bytes, cut on a rune boundary, with no control
// characters.
func TestUnconfirmedLimits(t *testing.T) {
	var hard []provisional.Decision
	for i := 0; i < 100; i++ {
		hard = append(hard, provisional.Decision{File: "a.md", Text: strings.Repeat("é", 400) + "\x1b[31m", Hard: true})
	}
	got := Unconfirmed(hard)
	if len(got) != MaxUnconfirmed || got[len(got)-1] != "and 37 more" {
		t.Fatalf("%d items, last %q", len(got), got[len(got)-1])
	}
	for _, s := range got {
		if len(s) > MaxUnconfirmedText || !utf8.ValidString(s) || strings.ContainsAny(s, "\x1b\n") {
			t.Fatalf("item out of bounds: %d bytes %q", len(s), s[:20])
		}
	}
	if u := Unconfirmed(nil); u == nil || len(u) != 0 {
		t.Fatal("no decisions must give an empty list, written as []")
	}
}

const noSiteYAML = `name: nightly
title: Nightly digest
site: false
data_class: personal
outbound:
  - host: api.example.org
    purpose: lookups
    data: a date
`

// An app with no site is declared in the same shape as any other, with every
// list empty, so a server reads it without a new schema.
func TestBuildAnAppWithNoSite(t *testing.T) {
	m, err := manifest.Parse([]byte(noSiteYAML))
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.WriteFile("app.yaml", []byte(noSiteYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	want := `{"card_pages":[],"card_roles":[],"data_class":"personal","hard_unconfirmed":[],"members":[],` +
		`"name":"nightly","network":[],"outbound":["api.example.org"],"public":[],"roles":[],"schema":1,` +
		`"smtp":"","webhooks":[]}` + "\n"
	// With no route table, and with the table every router starts with.
	for name, rt := range map[string]*router.Router{
		"none":    nil,
		"healthz": router.New(router.Options{PublicOrigin: "https://nightly.example.org"}),
	} {
		d, err := Build(m, rt)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := d.JSON()
		if string(b) != want {
			t.Errorf("%s:\n got %s\nwant %s", name, b, want)
		}
	}
}

func TestNoSiteRefusesARoute(t *testing.T) {
	m, _ := manifest.Parse([]byte(noSiteYAML))
	rt := router.New(router.Options{PublicOrigin: "https://nightly.example.org"})
	rt.HandleFunc("GET /{$}", access.Public("the landing page"), ok)
	t.Chdir(t.TempDir())
	os.WriteFile("app.yaml", []byte(noSiteYAML), 0o644)
	if _, err := Build(m, rt); err == nil || !strings.Contains(err.Error(), "no site") {
		t.Fatalf("err = %v", err)
	}
}

func TestASiteNeedsItsRouteTable(t *testing.T) {
	m, _ := manifest.Parse([]byte(appYAML))
	if _, err := assemble(m, nil); err == nil {
		t.Fatal("an app with a site was declared without its routes")
	}
}
