package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `
name: fellows
title: Fellowship enquiries
subdomain: enquiries
data_class: health
health_attestation: compliance/health-attestation.md
outbound:
  - host: api.anthropic.com
    purpose: Drafts a summary of each enquiry for staff
    data: The enquiry text, without the applicant's contact details
email:
  smtp_host: email-smtp.ap-southeast-2.amazonaws.com
  purpose: Replies to applicants
  data: The message staff write and the applicant's address
webhooks:
  - path: /hooks/github
    from: GitHub
    purpose: Rebuilds the public pages when their copy changes
roles:
  - name: admin
    label: Administrator
members:
  - fellowship_coordinators
`

func TestParse(t *testing.T) {
	m, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if m.Port != 8080 || m.SiteHost() != "enquiries.{$DOMAIN}" || len(m.Hosts()) != 1 || len(m.Roles) != 1 || m.Roles[0].Label != "Administrator" {
		t.Fatalf("%+v", m)
	}
	page := m.ConnectionsPage()
	for _, want := range []string{"title: Connections", "`api.anthropic.com`", "`/hooks/github`", "email-smtp", "`fellowship_coordinators`"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestHealthAttestation(t *testing.T) {
	m, _ := Parse([]byte(good))
	root := t.TempDir()
	if !m.HealthUnattested(root) {
		t.Fatal("no attestation file yet")
	}
	os.MkdirAll(filepath.Join(root, "compliance"), 0o755)
	os.WriteFile(filepath.Join(root, "compliance", "health-attestation.md"), []byte("x"), 0o644)
	if m.HealthUnattested(root) {
		t.Fatal("attestation exists")
	}
}

func TestCardRolesAndPages(t *testing.T) {
	y := "name: a\ntitle: A\nsubdomain: a\ndata_class: none\nroles:\n  - name: emergency\n    label: Emergency card\n    card: true\ncard_pages:\n  - path: /\n    label: Home page\n"
	m, err := Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Roles) != 1 || !m.Roles[0].Card || len(m.CardPages) != 1 || m.CardPages[0].Label != "Home page" {
		t.Fatalf("got %+v %+v", m.Roles, m.CardPages)
	}
}

func TestRefusals(t *testing.T) {
	for name, y := range map[string]string{
		"unknown field":           "name: a\ntitle: A\nsubdomain: a\ndata_class: none\nhosts: []\n",
		"bad class":               "name: a\ntitle: A\nsubdomain: a\ndata_class: secret\n",
		"url not host":            "name: a\ntitle: A\nsubdomain: a\ndata_class: none\noutbound:\n  - host: https://x.org/\n    purpose: p\n    data: d\n",
		"wildcard host":           "name: a\ntitle: A\nsubdomain: a\ndata_class: none\noutbound:\n  - host: '*.x.org'\n    purpose: p\n    data: d\n",
		"secret in text":          "name: a\ntitle: A\nsubdomain: a\ndata_class: none\noutbound:\n  - host: x.org\n    purpose: uses ANTHROPIC_API_KEY\n    data: d\n",
		"missing purpose":         "name: a\ntitle: A\nsubdomain: a\ndata_class: none\noutbound:\n  - host: x.org\n    data: d\n",
		"bad name":                "name: My App\ntitle: A\nsubdomain: a\ndata_class: none\n",
		"role as members":         "name: a\ntitle: A\nsubdomain: a\ndata_class: none\nmembers: [admin]\n",
		"user declared":           "name: a\ntitle: A\nsubdomain: a\ndata_class: none\nroles:\n  - name: user\n    label: User\n",
		"bad role name":           "name: a\ntitle: A\nsubdomain: a\ndata_class: none\nroles:\n  - name: Admin\n    label: A\n",
		"role twice":              "name: a\ntitle: A\nsubdomain: a\ndata_class: none\nroles:\n  - name: admin\n    label: A\n  - name: admin\n    label: B\n",
		"no label":                "name: a\ntitle: A\nsubdomain: a\ndata_class: none\nroles:\n  - name: admin\n",
		"quote in title":          "name: a\ntitle: 'A \"B\"'\nsubdomain: a\ndata_class: none\n",
		"card page without slash": "name: a\ntitle: A\nsubdomain: a\ndata_class: none\ncard_pages:\n  - path: home\n    label: Home\n",
		"card page wildcard":      "name: a\ntitle: A\nsubdomain: a\ndata_class: none\ncard_pages:\n  - path: /c/*\n    label: Home\n",
		"card page twice":         "name: a\ntitle: A\nsubdomain: a\ndata_class: none\ncard_pages:\n  - path: /\n    label: A\n  - path: /\n    label: B\n",
		"card page no label":      "name: a\ntitle: A\nsubdomain: a\ndata_class: none\ncard_pages:\n  - path: /\n",
	} {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
