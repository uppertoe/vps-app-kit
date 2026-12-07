// Package provisional finds the decisions an unattended build recorded as
// guesses for the author to confirm: a line holding "provisional:" in a
// comment, a Markdown paragraph or a list item, such as
//
//	# provisional: anyone signed in may read the published suggestions
//	// provisional: a moderator, not the author, may delete a suggestion
//	5. provisional: HARD: personal, because the app keeps each member's name
//
// A decision whose text begins "HARD:" is hard to undo (the organisation's
// network, the data class, or what leaves the server), and the app must not
// be deployed until a person confirms it.
//
// kitlint lists every decision as a warning. The declaration (package
// declaration) carries the hard ones, so that a server refuses an image
// built while one remained, and the publish job in app-ci.yml refuses to
// publish such an image with the same pattern (kitlint's
// TestPublishGateMatchesKitlint).
package provisional

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Pattern finds a provisional decision: the word "provisional", in lower
// case, followed by a colon, at the start of a line or after a space or a
// comment character, so that a word such as "nonprovisional:" or the
// backquoted example `provisional:` in prose is not one.
var Pattern = regexp.MustCompile(`(?:^|[\s#/*<!-])provisional:\s*(\S.*)$`)

// HardPrefix begins the text of a decision that is hard to undo.
const HardPrefix = "HARD:"

// Ext lists the files a provisional decision may be written in.
var Ext = map[string]bool{".go": true, ".md": true, ".yaml": true, ".yml": true, ".html": true, ".sql": true}

// skipDirs are never read: version control, vendored code and test fixtures,
// whose markers are examples rather than the app's own decisions.
var skipDirs = map[string]bool{".git": true, "vendor": true, "node_modules": true, "testdata": true}

// Decision is one provisional decision.
type Decision struct {
	// File is the path from the root, with forward slashes.
	File string
	// Line is the line the marker is on, from 1.
	Line int
	// Text is the decision, with any continuation lines joined to it and
	// without the HARD: prefix.
	Text string
	// Hard is true for a decision that is hard to undo.
	Hard bool
}

// Scan returns every provisional decision under root, in the order of a
// walk of the tree (files in lexical order, lines in order). A file it
// cannot read is skipped.
func Scan(root string) []Decision {
	var out []Decision
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !Ext[filepath.Ext(path)] {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		lines, err := readLines(path)
		if err != nil {
			return nil
		}
		for i, line := range lines {
			loc := Pattern.FindStringSubmatchIndex(line)
			if loc == nil {
				continue
			}
			what := line[loc[2]:loc[3]] + continuation(filepath.Ext(path), line[:loc[2]], line[loc[2]:loc[3]], lines[i+1:])
			what = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(what), "-->"))
			what = strings.TrimRight(what, ". ")
			dec := Decision{File: filepath.ToSlash(rel), Line: i + 1, Text: what}
			if rest, ok := strings.CutPrefix(what, HardPrefix); ok {
				dec.Hard, dec.Text = true, strings.TrimSpace(rest)
			}
			out = append(out, dec)
		}
		return nil
	})
	return out
}

// Hard returns the decisions under root that are hard to undo.
func Hard(root string) []Decision {
	var out []Decision
	for _, d := range Scan(root) {
		if d.Hard {
			out = append(out, d)
		}
	}
	return out
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines, nil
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
		if Pattern.MatchString(line) {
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
