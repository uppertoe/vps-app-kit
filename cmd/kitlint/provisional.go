package main

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// --- provisional decisions: a guess the author has still to confirm ---------

// provisionalRe finds a provisional decision: the word "provisional", in
// lower case, then a colon and the decision. It is written in a comment or
// a doc, such as
//
//	# provisional: anyone signed in may read the published suggestions
//	// provisional: a moderator, not the author, may delete a suggestion
//	provisional: the suggestions are kept for two years
var provisionalRe = regexp.MustCompile(`(?:^|[\s#/*<!-])provisional:\s*(\S.*)$`)

// provisionalExt lists the files a provisional decision may be written in.
var provisionalExt = map[string]bool{".go": true, ".md": true, ".yaml": true, ".yml": true, ".html": true, ".sql": true}

// hardPrefix marks a provisional decision that is hard to undo: the
// organisation's network, the data class, or what leaves the server. An
// unattended build records the most restrictive choice as
//
//	# provisional: HARD: personal, the narrowest class that fits the brief
//
// and the app must not be deployed until a person confirms it. The publish
// job in app-ci.yml refuses to publish an image while such a line remains,
// with the same pattern as provisionalRe (TestPublishGateMatchesKitlint).
const hardPrefix = "HARD:"

// checkProvisional lists every provisional decision as a warning, so that CI
// shows each one on every run until the author confirms or changes it and
// the marker is removed. A provisional decision never fails the run: it lets
// an unattended build record its best guess and carry on, rather than stop
// for each question only the author can answer.
//
// A decision marked hard to undo (provisional: HARD: ...) is listed first,
// under a rule of its own, and in a GitHub Actions run it is also written to
// the job's summary, so that it is seen before anyone deploys.
func checkProvisional(root string, _ *manifest.Manifest) []finding {
	var out, hard []finding
	var count provisionalCount
	defer func() { summariseHard(hard) }()
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata":
				if path != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !provisionalExt[filepath.Ext(path)] {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var lines []string
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		for i, line := range lines {
			loc := provisionalRe.FindStringSubmatchIndex(line)
			if loc == nil {
				continue
			}
			what := line[loc[2]:loc[3]] + continuation(filepath.Ext(path), line[:loc[2]], line[loc[2]:loc[3]], lines[i+1:])
			what = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(what), "-->"))
			what = strings.TrimRight(what, ". ")
			pos := fmt.Sprintf("%s:%d", filepath.ToSlash(rel), i+1)
			count.add(filepath.ToSlash(rel))
			if rest, ok := strings.CutPrefix(what, hardPrefix); ok {
				count.hard++
				hard = append(hard, finding{pos, "provisional-hard",
					"A hard-to-undo decision has not been confirmed: " + strings.TrimSpace(rest) +
						". Do not deploy the app until a person has confirmed it, then remove the marker or change the decision."})
				continue
			}
			out = append(out, finding{pos, "provisional",
				"a provisional decision the author has not yet confirmed: " + what + ". Ask the author, then remove the marker or change the decision"})
		}
		return nil
	})
	if count.total > 0 {
		out = append(out, finding{"design-docs/_index.md", "provisional-count", count.String()})
		summariseCount(count)
	}
	return append(hard, out...)
}

// maxContinuation is the most lines a provisional decision may run on to.
const maxContinuation = 20

// continuation returns the rest of a provisional decision that runs on past
// its line, joined with spaces: the following lines of the same comment, or,
// in Markdown, the rest of the paragraph or list item. before is the text on
// the marker's line before the decision. It stops at a blank line, another
// marker, the end of the comment, or the start of anything else.
func continuation(ext, before, first string, rest []string) string {
	lead := strings.TrimSpace(before)
	// tail is what comes just before the marker, such as the "#" of a
	// comment after a YAML value.
	tail := strings.TrimSpace(strings.TrimSuffix(lead, "provisional:"))
	var prefix, closer string
	switch {
	case strings.Contains(lead, "<!--"):
		closer = "-->"
	case strings.Contains(lead, "/*"):
		closer = "*/"
	case strings.HasPrefix(lead, "|"):
		return "" // a table cell ends with its row
	case strings.HasPrefix(lead, "//") || strings.HasSuffix(tail, "//"):
		prefix = "//"
	case (strings.HasPrefix(lead, "#") || strings.HasSuffix(tail, " #")) && ext != ".md":
		prefix = "#" // a comment line, or a comment after a YAML value
	case strings.HasPrefix(lead, "--") || strings.HasSuffix(tail, " --"):
		prefix = "--"
	case ext == ".md":
	default:
		return ""
	}
	if closer != "" && strings.Contains(first, closer) {
		return ""
	}
	var b strings.Builder
	for i, line := range rest {
		if i == maxContinuation {
			break
		}
		t := strings.TrimSpace(line)
		if provisionalRe.MatchString(line) {
			break
		}
		switch {
		case closer != "":
			if j := strings.Index(t, closer); j >= 0 {
				t = strings.TrimSpace(t[:j])
				if t != "" {
					b.WriteString(" " + t)
				}
				return b.String()
			}
		case prefix != "":
			if !strings.HasPrefix(t, prefix) {
				return b.String()
			}
			t = strings.TrimSpace(strings.TrimPrefix(t, prefix))
		default: // a Markdown paragraph or list item
			if mdBreak.MatchString(line) {
				return b.String()
			}
		}
		if t == "" {
			return b.String()
		}
		b.WriteString(" " + t)
	}
	return b.String()
}

// mdBreak matches a Markdown line that starts something new rather than
// continuing a paragraph or list item: a blank line, a list item, a
// heading, a table row, a fence, a quote, an HTML comment or a rule.
var mdBreak = regexp.MustCompile(`^\s*($|[-*+]\s|\d+[.)]\s|#|\||` + "```" + `|~~~|>|<!--|---)`)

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
