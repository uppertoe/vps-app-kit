package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// An htmx poll asks the server again and again for as long as a page is
// open, so a page left open in a background tab keeps the server, the
// database and the visitor's battery busy for nothing. A poll is allowed,
// with two conditions, which kitlint all warns about:
//
//   - a template comment beginning "poll:" on the line before the element,
//     or on its own line, says why the page cannot wait for the visitor to
//     ask, such as {{/* poll: the export runs for a minute and shows its progress */}};
//   - the element carries data-poll, which the app's JavaScript uses to
//     cancel the element's requests while the tab is hidden and to refresh
//     it once the tab is shown again (see the kit's README).
//
// A filter expression in hx-trigger, such as [document.visibilityState ==
// 'visible'], needs htmx to evaluate script, which the kit's htmx
// configuration (allowEval false, for the CSP) switches off, so a trigger
// with a filter never fires.
var (
	reTriggerTag = regexp.MustCompile(`(?is)<[a-z][^>]*?\shx-trigger\s*=\s*("[^"]*"|'[^']*')[^>]*>`)
	rePollEvery  = regexp.MustCompile(`(?i)(^|[\s,"'])every\s+\d`)
	rePollDelay  = regexp.MustCompile(`(?i)(^|[\s,"'])load\b[^,]*\bdelay:`)
	reDataPoll   = regexp.MustCompile(`(?i)\sdata-poll(\s|=|>|/)`)
	rePollReason = regexp.MustCompile(`(?i)(\{\{-?\s*/\*|<!--)\s*poll:\s*\S`)
)

func checkPolls(root string) ([]finding, error) {
	var out []finding
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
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
		if !strings.HasSuffix(path, ".html") && !strings.HasSuffix(path, ".tmpl") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		out = append(out, pollFindings(rel, string(b))...)
		return nil
	})
	return out, err
}

// pollFindings returns a warning for each htmx poll in a template that
// gives no reason or does not pause in a hidden tab, and for each trigger
// filter, which never fires under the kit's htmx settings.
func pollFindings(rel, s string) []finding {
	var out []finding
	lineOf := func(i int) int { return strings.Count(s[:i], "\n") + 1 }
	for _, m := range reTriggerTag.FindAllStringSubmatchIndex(s, -1) {
		tag := s[m[0]:m[1]]
		trigger := s[m[2]+1 : m[3]-1]
		pos := fmt.Sprintf("%s:%d", rel, lineOf(m[0]))
		if strings.Contains(trigger, "[") {
			out = append(out, finding{pos, "htmx", "hx-trigger has a filter in square brackets, which htmx never runs under the kit's settings (allowEval is false for the CSP), so the trigger never fires; decide in app.js instead"})
		}
		if !rePollEvery.MatchString(trigger) && !rePollDelay.MatchString(trigger) {
			continue
		}
		if !rePollReason.MatchString(precedingLine(s, m[0])) {
			out = append(out, finding{pos, "poll", "this element polls the server; put a template comment such as {{/* poll: why the page cannot wait for the visitor */}} on the line before it, or ask for the page only when the visitor acts"})
		}
		if !reDataPoll.MatchString(tag) {
			out = append(out, finding{pos, "poll", "this element polls the server and lacks data-poll, so its requests carry on while the tab is hidden; add data-poll, which the app's JavaScript uses to pause the poll (see the kit's README)"})
		}
	}
	return out
}

// precedingLine is the text from the start of the line before i up to i:
// the line before the element and the element's own line up to its tag.
func precedingLine(s string, i int) string {
	start := strings.LastIndex(s[:i], "\n")
	if start > 0 {
		if prev := strings.LastIndex(s[:start], "\n"); prev >= 0 {
			start = prev
		} else {
			start = 0
		}
	}
	if start < 0 {
		start = 0
	}
	return s[start:i]
}
