package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/provisional"
)

// --- provisional decisions: a guess the author has still to confirm ---------

// checkProvisional lists every provisional decision (package provisional) as
// a warning, so that CI shows each one on every run until the author
// confirms or changes it and the marker is removed. A provisional decision
// never fails the run: it lets an unattended build record its best guess and
// carry on, rather than stop for each question only the author can answer.
//
// A decision marked hard to undo (provisional: HARD: ...) is listed first,
// under a rule of its own, and in a GitHub Actions run it is also written to
// the job's summary, so that it is seen before anyone deploys. Two other
// places refuse such an app: the publish job in app-ci.yml refuses to
// publish its image, with the same pattern (TestPublishGateMatchesKitlint),
// and the declaration lists the decision, so that a server refuses an image
// built while it remained.
func checkProvisional(root string, _ *manifest.Manifest) []finding {
	var out, hard []finding
	var count provisionalCount
	defer func() { summariseHard(hard) }()
	for _, d := range provisional.Scan(root) {
		pos := fmt.Sprintf("%s:%d", d.File, d.Line)
		count.add(d.File)
		if d.Hard {
			count.hard++
			hard = append(hard, finding{pos, "provisional-hard",
				"A hard-to-undo decision has not been confirmed: " + d.Text +
					". Do not deploy the app until a person has confirmed it, then remove the marker or change the decision."})
			continue
		}
		out = append(out, finding{pos, "provisional",
			"a provisional decision the author has not yet confirmed: " + d.Text + ". Ask the author, then remove the marker or change the decision"})
	}
	if count.total > 0 {
		out = append(out, finding{"design-docs/_index.md", "provisional-count", count.String()})
		summariseCount(count)
	}
	return append(hard, out...)
}

// summariseHard writes the hard-to-undo provisional decisions to the GitHub
// Actions job summary, when there is one.
func summariseHard(hard []finding) {
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if len(hard) == 0 || path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprint(f, "## Hard-to-undo decisions that nobody has confirmed\n\nDo not deploy this app until a person has confirmed each of these decisions.\n\n")
	for _, h := range hard {
		fmt.Fprintf(f, "- `%s`: %s\n", h.pos, h.msg)
	}
}

// --- privacy: the template's placeholder text left in place -----------------

// privacyPlaceholders are the phrases the template's privacy page and
// privacy design doc carry until the author replaces them. Each is the
// template's own instruction to the author, so none belongs in a real
// policy.
var privacyPlaceholders = []string{
	"Replace this page with",
	"Replace this row",
	"State each kind of information",
	"State who can see each kind",
	"State where the information is stored",
	"State how long each kind of information",
	"State each retention period",
}

// checkPrivacyPlaceholders warns, on every line, when an app that holds
// personal or health information still publishes the template's placeholder
// privacy page, or keeps its placeholder privacy design doc. Like every
// health and privacy check, it warns and never fails the run: what the app
// tells people is the author's to write.
func checkPrivacyPlaceholders(root string, m *manifest.Manifest) []finding {
	if m.DataClass == manifest.DataNone {
		return nil
	}
	var out []finding
	for _, rel := range []string{
		filepath.Join("internal", "web", "templates", "privacy.html"),
		filepath.Join("design-docs", "privacy.md"),
	} {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			for _, p := range privacyPlaceholders {
				if strings.Contains(line, p) {
					out = append(out, finding{fmt.Sprintf("%s:%d", filepath.ToSlash(rel), i+1), "privacy",
						"the privacy text still holds the template's placeholder (\"" + p + "\"); an app whose data_class is " + string(m.DataClass) +
							" should replace it with what the app holds, who sees it, where it is kept and for how long, before anyone relies on the page"})
					break
				}
			}
		}
	}
	return out
}

// provisionalCount counts the provisional decisions by where they are
// written, so that CI shows how much of an unattended build is still a
// guess: the seven decisions, the table rules in app.yaml, and the cells of
// the access matrix, as well as the rest.
type provisionalCount struct {
	total, hard, log, manifest, matrix, other int
}

func (c *provisionalCount) add(rel string) {
	c.total++
	switch rel {
	case "design-docs/_index.md":
		c.log++
	case "app.yaml":
		c.manifest++
	case "design-docs/access-matrix.md", "access-matrix.md":
		c.matrix++
	default:
		c.other++
	}
}

func (c provisionalCount) String() string {
	plural := func(n int, one, many string) string {
		if n == 1 {
			return fmt.Sprintf("%d %s", n, one)
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	return fmt.Sprintf("%s remain unconfirmed: %d in the decisions log (design-docs/_index.md), %d in app.yaml, %d in the access matrix and %d elsewhere. %s hard to undo",
		plural(c.total, "provisional decision", "provisional decisions"), c.log, c.manifest, c.matrix, c.other,
		map[bool]string{true: "One is", false: fmt.Sprintf("%d are", c.hard)}[c.hard == 1])
}

// summariseCount writes the count to the GitHub Actions job summary, when
// there is one.
func summariseCount(c provisionalCount) {
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "## Provisional decisions\n\n| Where | Unconfirmed |\n|---|---|\n| The decisions log (`design-docs/_index.md`) | %d |\n| `app.yaml`, such as the table rules | %d |\n| The access matrix | %d |\n| Elsewhere | %d |\n| All, of which %d are hard to undo | %d |\n\n",
		c.log, c.manifest, c.matrix, c.other, c.hard, c.total)
}
