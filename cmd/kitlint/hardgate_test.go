package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// publishGate returns the script of the publish job's step that refuses to
// publish while a provisional: HARD: line remains, read from app-ci.yml.
func publishGate(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "app-ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				ID  string `yaml:"id"`
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	steps := wf.Jobs["publish"].Steps
	for i, s := range steps {
		if s.ID == "hard" {
			// The gate must come before anything that builds or pushes.
			for _, before := range steps[:i] {
				if before.Run != "" {
					t.Errorf("the publish job runs %q before the gate", before.Run)
				}
			}
			return s.Run
		}
	}
	t.Fatal("app-ci.yml's publish job has no step with id hard")
	return ""
}

func runGate(t *testing.T, script, dir string) (string, string, error) {
	t.Helper()
	summary := filepath.Join(t.TempDir(), "summary.md")
	cmd := exec.Command("bash", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GITHUB_STEP_SUMMARY="+summary)
	out, err := cmd.CombinedOutput()
	sum, _ := os.ReadFile(summary)
	return string(out), string(sum), err
}

// A fixture app with one hard-to-undo decision still provisional cannot be
// published, and can once the marker is removed.
func TestPublishGate(t *testing.T) {
	script := publishGate(t)
	root := t.TempDir()
	write(t, root, "app.yaml", "name: demo\n# provisional: an admin role\n")
	write(t, root, "design-docs/_index.md", "## Decisions\n\n5. provisional: HARD: personal, because the app keeps names\n")
	write(t, root, "AGENTS.md", "Mark the line `provisional: HARD:` in the log.\n")
	write(t, root, "testdata/x.md", "provisional: HARD: never read\n")
	out, sum, err := runGate(t, script, root)
	if err == nil {
		t.Fatalf("the gate published an app with a hard decision waiting:\n%s", out)
	}
	for _, want := range []string{"Do not deploy this app until a person has confirmed each of these decisions.", "design-docs/_index.md:3"} {
		if !strings.Contains(out, want) || !strings.Contains(sum, want) {
			t.Errorf("the output or summary lacks %q:\n%s\n%s", want, out, sum)
		}
	}
	if !strings.Contains(sum, "## Hard-to-undo decisions that nobody has confirmed") {
		t.Errorf("the summary:\n%s", sum)
	}
	if strings.Contains(out, "AGENTS.md") || strings.Contains(out, "testdata") {
		t.Errorf("the gate counted an example or testdata:\n%s", out)
	}
	write(t, root, "design-docs/_index.md", "## Decisions\n\n5. personal, because the app keeps names\n")
	if out, _, err := runGate(t, script, root); err != nil {
		t.Fatalf("the gate refused an app with no hard decision waiting: %v\n%s", err, out)
	}
}

// The gate and kitlint find the same lines, so that what kitlint lists as
// provisional-hard is exactly what stops a publish.
func TestPublishGateMatchesKitlint(t *testing.T) {
	script := publishGate(t)
	root := t.TempDir()
	lines := map[string]string{
		"app.yaml":               "# provisional: HARD: personal\n",
		"internal/web/x.go":      "package web\n\n// provisional: HARD: nothing leaves the server\n",
		"design-docs/privacy.md": "<!-- provisional: HARD: no network page -->\n",
		"docs/notes.md":          "Inline provisional:HARD: squeezed\nWritten `provisional: HARD:` as an example\n",
		"static/x.css":           "/* provisional: HARD: not a file kitlint reads */\n",
	}
	for rel, body := range lines {
		write(t, root, rel, body)
	}
	var want []string
	for _, f := range checkProvisional(root, &manifest.Manifest{}) {
		if f.rule == "provisional-hard" {
			want = append(want, f.pos)
		}
	}
	if len(want) != 4 {
		t.Fatalf("kitlint found %v; the fixture holds four hard lines", want)
	}
	out, _, _ := runGate(t, script, root)
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "./") {
			parts := strings.SplitN(strings.TrimPrefix(l, "./"), ":", 3)
			got = append(got, parts[0]+":"+parts[1])
		}
	}
	if strings.Join(sorted(got), " ") != strings.Join(sorted(want), " ") {
		t.Errorf("the gate found %v, kitlint %v", got, want)
	}
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
