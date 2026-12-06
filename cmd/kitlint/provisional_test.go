package main

import (
	"os"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

func TestProvisional(t *testing.T) {
	root := t.TempDir()
	write(t, root, "app.yaml", "name: demo\n# provisional: suggestions are kept for two years\n")
	write(t, root, "internal/web/handlers.go", "package web\n\n// provisional: a moderator may delete a suggestion\nfunc x() {}\n")
	write(t, root, "design-docs/privacy.md", "Intro.\n\n<!-- provisional: the contact is the app's owner -->\n")
	write(t, root, "docs/DECISIONS.md", "Write `provisional: what you guessed` and CI lists it.\n")
	write(t, root, "AGENTS.md", "Nothing provisional here: a word in prose is not a marker.\n")
	write(t, root, "testdata/x.go", "// provisional: never read\n")
	fs := checkProvisional(root, &manifest.Manifest{})
	got := map[string]string{}
	for _, f := range fs {
		got[f.pos] = f.msg
	}
	for pos, want := range map[string]string{
		"app.yaml:2":                 "suggestions are kept for two years. Ask",
		"internal/web/handlers.go:3": "a moderator may delete a suggestion. Ask",
		"design-docs/privacy.md:3":   "the contact is the app's owner. Ask",
	} {
		if !strings.Contains(got[pos], want) {
			t.Errorf("%s: %q, want %q", pos, got[pos], want)
		}
	}
	if len(fs) != 4 || fs[3].rule != "provisional-count" {
		t.Errorf("%d warnings, want 3 and the count (a marker in backticks, in prose or under testdata is not one):\n%s", len(fs), rules(fs))
	}
}

const placeholderPage = `{{define "content"}}
<p>Replace this page with the app's privacy policy.</p>
<p>State who can see each kind of information.</p>
{{end}}
`

func TestPrivacyPlaceholders(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/web/templates/privacy.html", placeholderPage)
	write(t, root, "design-docs/privacy.md", "| Information | About whom |\n|---|---|\n| Replace this row | |\n")
	personal := &manifest.Manifest{DataClass: manifest.DataPersonal}
	fs := checkPrivacyPlaceholders(root, personal)
	if len(fs) != 3 || fs[0].pos != "internal/web/templates/privacy.html:2" || fs[2].pos != "design-docs/privacy.md:3" {
		t.Fatalf("placeholders not found:\n%v", fs)
	}
	if fs := checkPrivacyPlaceholders(root, &manifest.Manifest{DataClass: manifest.DataNone}); len(fs) != 0 {
		t.Errorf("an app holding nothing about people was asked for a policy: %v", fs)
	}
	write(t, root, "internal/web/templates/privacy.html", "<p>The app keeps the suggestions people send for two years.</p>\n")
	write(t, root, "design-docs/privacy.md", "| Suggestions | The people who send them | Moderators |\n")
	if fs := checkPrivacyPlaceholders(root, personal); len(fs) != 0 {
		t.Errorf("a written policy was flagged: %v", fs)
	}
}

// A hard-to-undo decision is listed first, under its own rule, and written
// to the job summary.
func TestProvisionalHard(t *testing.T) {
	root := t.TempDir()
	write(t, root, "app.yaml", "name: demo\n# provisional: an admin role\n# provisional: HARD: personal, the narrowest class that fits\n")
	summary := root + "/summary.md"
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	fs := checkProvisional(root, &manifest.Manifest{})
	if len(fs) != 3 || fs[0].rule != "provisional-hard" || fs[0].pos != "app.yaml:3" || fs[1].rule != "provisional" || fs[2].rule != "provisional-count" {
		t.Fatalf("%s", rules(fs))
	}
	if fs[0].msg != "A hard-to-undo decision has not been confirmed: personal, the narrowest class that fits. Do not deploy the app until a person has confirmed it, then remove the marker or change the decision." {
		t.Errorf("%s", fs[0].msg)
	}
	b, _ := os.ReadFile(summary)
	if !strings.Contains(string(b), "Do not deploy this app") || !strings.Contains(string(b), "`app.yaml:3`") {
		t.Errorf("the summary:\n%s", b)
	}
}

// A decision that runs on past its line is read to its end: the rest of a
// Markdown paragraph or list item, or the following lines of the same
// comment. Clean-room round 4 saw decisions cut off where the doc wrapped
// before a backtick.
func TestProvisionalRunsOn(t *testing.T) {
	root := t.TempDir()
	write(t, root, "design-docs/access-matrix.md", "| Action | Owner |\n|---|---|\n| Lend `loan.create` provisional: a cell | no |\n\n"+
		"- provisional: the brief's single row \"Register or retire an asset\n  `asset.edit`\" is split, because one row is one request.\n"+
		"- provisional: `asset.labels`, `category.add`, `location.add`,\n  `fault.list` and `fault.resolve` are added.\n\n"+
		"provisional: a paragraph\nthat wraps\n\nNot part of it.\n")
	write(t, root, "app.yaml", "# provisional: the loans are read by\n# their borrower and administrators\nrecords: []\n# provisional: one line\nname: demo\n")
	write(t, root, "internal/web/x.go", "package web\n\n// provisional: a moderator may\n// delete a suggestion.\n//\n// Not part of it.\nfunc x() {} // provisional: trailing\n")
	write(t, root, "internal/web/templates/x.html", "<!-- provisional: the page\n     is public -->\n<p>x</p>\n")
	write(t, root, "design-docs/_index.md", "1. provisional: HARD: personal, because the app keeps\n   each borrower's address.\n2. provisional: no card pages.\n")
	got := map[string]string{}
	for _, f := range checkProvisional(root, &manifest.Manifest{}) {
		got[f.pos] = f.msg
	}
	for pos, want := range map[string]string{
		"design-docs/access-matrix.md:3":  "confirmed: a cell | no |. Ask",
		"design-docs/access-matrix.md:5":  "confirmed: the brief's single row \"Register or retire an asset `asset.edit`\" is split, because one row is one request. Ask",
		"design-docs/access-matrix.md:7":  "confirmed: `asset.labels`, `category.add`, `location.add`, `fault.list` and `fault.resolve` are added. Ask",
		"design-docs/access-matrix.md:10": "confirmed: a paragraph that wraps. Ask",
		"app.yaml:1":                      "confirmed: the loans are read by their borrower and administrators. Ask",
		"app.yaml:4":                      "confirmed: one line. Ask",
		"internal/web/x.go:3":             "confirmed: a moderator may delete a suggestion. Ask",
		"internal/web/x.go:7":             "confirmed: trailing. Ask",
		"internal/web/templates/x.html:1": "confirmed: the page is public. Ask",
		"design-docs/_index.md:1":         "confirmed: personal, because the app keeps each borrower's address. Do not deploy",
		"design-docs/_index.md:3":         "confirmed: no card pages. Ask",
	} {
		if !strings.Contains(got[pos], want) {
			t.Errorf("%s: %q\nwant %q", pos, got[pos], want)
		}
	}
	count := got["design-docs/_index.md"]
	if !strings.Contains(count, "11 provisional decisions remain unconfirmed: 2 in the decisions log (design-docs/_index.md), 2 in app.yaml, 4 in the access matrix and 3 elsewhere. One is hard to undo") {
		t.Errorf("the count: %q", count)
	}
}

// A YAML comment is read whole wherever it sits: indented above a list
// item, as clean-room round 5 wrote its table rules, or after a value, and
// the same for a comment after SQL. The YAML below is Bookings' own.
func TestProvisionalYAMLComments(t *testing.T) {
	root := t.TempDir()
	write(t, root, "app.yaml", `records:
  # provisional: a reservation's details are read and cancelled by the member
  # who made it and by administrators; other members see only that the slot
  # is taken (see the Unrestricted reasons in design-docs/records.md).
  - table: reservations
    read: managed:admin
data_class: personal # provisional: HARD: personal, because each booking
                     # keeps the member's name and address.
health_attestation: x
`)
	write(t, root, "internal/store/migrations/0002.sql", "CREATE TABLE x (id INTEGER); -- provisional: kept for\n-- two years.\nCREATE TABLE y (id INTEGER);\n")
	got := map[string]string{}
	for _, f := range checkProvisional(root, &manifest.Manifest{}) {
		got[f.pos] = f.msg
	}
	for pos, want := range map[string]string{
		"app.yaml:2":                           "confirmed: a reservation's details are read and cancelled by the member who made it and by administrators; other members see only that the slot is taken (see the Unrestricted reasons in design-docs/records.md). Ask",
		"app.yaml:7":                           "confirmed: personal, because each booking keeps the member's name and address. Do not deploy",
		"internal/store/migrations/0002.sql:1": "confirmed: kept for two years. Ask",
	} {
		if !strings.Contains(got[pos], want) {
			t.Errorf("%s: %q\nwant %q", pos, got[pos], want)
		}
	}
}
