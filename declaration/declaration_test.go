package declaration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/manifest"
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

func TestBuild(t *testing.T) {
	m, rt := build(t)
	d, err := Build(m, rt)
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.JSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"card_pages":["/board"],"card_roles":["emergency"],"data_class":"personal",` +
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
	if len(back) != 12 {
		t.Fatalf("expected 12 fields, got %d: %s", len(back), b)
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
