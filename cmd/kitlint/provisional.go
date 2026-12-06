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
		for n := 1; sc.Scan(); n++ {
			mm := provisionalRe.FindStringSubmatch(sc.Text())
			if mm == nil {
				continue
			}
			what := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(mm[1]), "-->"))
			pos := fmt.Sprintf("%s:%d", filepath.ToSlash(rel), n)
			if rest, ok := strings.CutPrefix(what, hardPrefix); ok {
				hard = append(hard, finding{pos, "provisional-hard",
					"A hard-to-undo decision has not been confirmed: " + strings.TrimSuffix(strings.TrimSpace(rest), ".") +
						". Do not deploy the app until a person has confirmed it, then remove the marker or change the decision."})
				continue
			}
			out = append(out, finding{pos, "provisional",
				"a provisional decision the author has not yet confirmed: " + what + ". Ask the author, then remove the marker or change the decision"})
		}
		return nil
	})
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
