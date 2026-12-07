package provisional

import (
	"os"
	"path/filepath"
	"testing"
)

// Scan finds ordinary and hard decisions in the app's files, skips test
// fixtures and backquoted examples, and Hard keeps only the hard ones.
func TestScanAndHard(t *testing.T) {
	root := t.TempDir()
	for rel, body := range map[string]string{
		"app.yaml":              "name: demo # provisional: an admin role\n",
		"design-docs/_index.md": "1. provisional: HARD: no network page,\n   because the brief names none\n",
		"AGENTS.md":             "Mark the line `provisional: HARD:` in the log.\n",
		"testdata/x.md":         "provisional: HARD: a fixture\n",
		"static/x.css":          "/* provisional: HARD: not a file that is read */\n",
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	all := Scan(root)
	if len(all) != 2 {
		t.Fatalf("Scan found %+v", all)
	}
	hard := Hard(root)
	if len(hard) != 1 {
		t.Fatalf("Hard found %+v", hard)
	}
	want := Decision{File: "design-docs/_index.md", Line: 1, Text: "no network page, because the brief names none", Hard: true}
	if hard[0] != want {
		t.Fatalf("got %+v, want %+v", hard[0], want)
	}
}
