package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPollFindings(t *testing.T) {
	for name, c := range map[string]struct {
		src  string
		want []string // a substring of each finding's message, in order
	}{
		"a button": {`<button hx-post="/notes" hx-trigger="click">Save</button>`, nil},
		"a poll with a reason, paused when hidden": {
			"{{/* poll: the export shows its progress while it runs */}}\n<div hx-get=\"/export/1\" hx-trigger=\"every 5s\" data-poll></div>", nil},
		"an HTML comment as the reason, on the same line": {
			`<!-- poll: queue length --><div hx-get="/q" hx-trigger="every 10s" data-poll="queue"></div>`, nil},
		"a poll without a reason": {
			`<div hx-get="/q" hx-trigger="every 2s" data-poll></div>`, []string{"put a template comment"}},
		"a poll that carries on in a hidden tab": {
			"{{/* poll: progress */}}\n<div hx-get=\"/q\" hx-trigger=\"every 2s\"></div>", []string{"lacks data-poll"}},
		"neither": {
			`<div hx-get="/q" hx-trigger='load, every 30s'></div>`, []string{"put a template comment", "lacks data-poll"}},
		"a reason two lines above does not count": {
			"{{/* poll: progress */}}\n<p>Text</p>\n<div hx-get=\"/q\" hx-trigger=\"every 2s\" data-poll></div>", []string{"put a template comment"}},
		"a self-renewing load delay": {
			`<div hx-get="/q" hx-trigger="load delay:3s" hx-swap="outerHTML"></div>`, []string{"put a template comment", "lacks data-poll"}},
		"a filter never fires": {
			`<div hx-get="/q" hx-trigger="click[ctrlKey]"></div>`, []string{"filter in square brackets"}},
		"a filtered poll": {
			"{{/* poll: progress */}}\n<div hx-get=\"/q\" hx-trigger=\"every 5s [document.visibilityState === 'visible']\" data-poll></div>", []string{"filter in square brackets"}},
		"a reason in a multi-line tag": {
			"{{- /* poll: progress */ -}}\n<div\n  hx-get=\"/q\"\n  hx-trigger=\"every 5s\"\n  data-poll></div>", nil},
		"the word every in another attribute": {
			`<div title="every 5 minutes" hx-trigger="click"></div>`, nil},
	} {
		got := pollFindings("t.html", c.src)
		if len(got) != len(c.want) {
			t.Errorf("%s: %d findings, want %d: %v", name, len(got), len(c.want), got)
			continue
		}
		for i, w := range c.want {
			if !strings.Contains(got[i].msg, w) {
				t.Errorf("%s: finding %d is %q, want it to say %q", name, i, got[i].msg, w)
			}
		}
	}
}

// kitlint all walks the templates, and skips testdata.
func TestCheckPollsWalksTemplates(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, s string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	poll := `<div hx-get="/q" hx-trigger="every 2s"></div>`
	write("internal/web/templates/queue.html", poll)
	write("internal/web/testdata/queue.html", poll)
	got := must(checkPolls(dir))
	if len(got) != 2 || !strings.HasPrefix(got[0].pos, filepath.Join("internal", "web", "templates", "queue.html")+":1") {
		t.Fatalf("%v", got)
	}
}
