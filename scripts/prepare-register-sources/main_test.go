package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/register"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

func write(t *testing.T, dir, name, value string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, dir string) string {
	t.Helper()
	git(t, dir, "add", ".")
	git(t, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "Fixture")
	return git(t, dir, "rev-parse", "HEAD")
}

const manifest = `schema: 1
component: Fixture
slug: fixture
roots: []
capabilities:
  - id: fixture.example
    name: Fixture example
    kind: capability
    summary: A synthetic capability for the source check.
    code: [example.go]
    tests: [example_test.go]
`

func repository(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "capabilities.yaml", manifest)
	write(t, dir, "example.go", "package example\n")
	write(t, dir, "example_test.go", "package example\n")
	commit(t, dir)
	return dir
}

func catalogue(t *testing.T, dir, ref string) {
	t.Helper()
	write(t, dir, "features/sources.yaml", fmt.Sprintf(`schema: 1
components:
  - name: Circuit
    repo: circuit
    github: example/circuit
    self: true
    ref: HEAD
    manifest: capabilities.yaml
  - name: External
    repo: external
    github: example/external
    ci_workflow: ci.yml
    ref: %s
    manifest: capabilities.yaml
`, ref))
	b, err := os.ReadFile("../../renovate.json")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "renovate.json", string(b))
	commit(t, dir)
}

func TestPinAndCheckNewManifest(t *testing.T) {
	for _, state := range []string{"valid", "new missing code", "invalid schema"} {
		t.Run(state, func(t *testing.T) {
			external, self := repository(t), repository(t)
			old := git(t, external, "rev-parse", "HEAD")
			switch state {
			case "valid":
				write(t, external, "example.go", "package example\n// A later committed change.\n")
			case "new missing code":
				write(t, external, "capabilities.yaml", strings.Replace(manifest, "code: [example.go]", "code: [missing.go]", 1))
			case "invalid schema":
				write(t, external, "capabilities.yaml", strings.Replace(manifest, "schema: 1", "schema: 999", 1))
			}
			newRef := commit(t, external)
			if old == newRef {
				t.Fatal("fixture did not advance")
			}
			catalogue(t, self, newRef)
			work := t.TempDir()
			checkouts := filepath.Join(work, "checkouts")
			fetch := func(_ context.Context, url, out string) error {
				if url != "https://github.com/example/external.git" {
					return fmt.Errorf("unexpected public source %s", url)
				}
				git(t, work, "clone", "--no-hardlinks", "--no-checkout", external, out)
				return nil
			}
			if err := prepare(context.Background(), self, checkouts, fetch); err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(work, "sources.lock.yaml")
			err := register.Pin(filepath.Join(self, "features/sources.yaml"), self, checkouts, lock, nil)
			if state == "invalid schema" {
				if err == nil {
					t.Fatal("corrupt manifest was pinned")
				}
				if _, err := os.Stat(lock); !os.IsNotExist(err) {
					t.Fatal("failed pin left a lock")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			components, err := register.LoadSources(lock, self, checkouts)
			if err != nil {
				t.Fatal(err)
			}
			errors := 0
			for _, c := range components {
				if !commitID.MatchString(c.Source.Ref) {
					t.Fatalf("unfrozen lock ref %s", c.Source.Ref)
				}
				if !c.Source.Self && c.Source.Ref != newRef {
					t.Fatal("lock did not use proposed new commit")
				}
				for _, finding := range register.Check(c, components, nil, nil) {
					if finding.Severity == "error" {
						errors++
					}
				}
			}
			if (errors > 0) != (state == "new missing code") {
				t.Fatalf("manifest errors = %d for %s", errors, state)
			}
			again := filepath.Join(work, "again.lock.yaml")
			if err := register.Pin(filepath.Join(self, "features/sources.yaml"), self, checkouts, again, nil); err != nil {
				t.Fatal(err)
			}
			a, _ := os.ReadFile(lock)
			b, _ := os.ReadFile(again)
			if string(a) != string(b) {
				t.Fatal("same sources produced different locks")
			}
		})
	}
}

func TestManagerCoverageFailsBeforeFetch(t *testing.T) {
	for _, state := range []string{"abbreviated", "unmatched row", "no manager", "self matched"} {
		t.Run(state, func(t *testing.T) {
			dir := repository(t)
			catalogue(t, dir, strings.Repeat("a", 40))
			p := filepath.Join(dir, "features/sources.yaml")
			b, _ := os.ReadFile(p)
			s := string(b)
			switch state {
			case "abbreviated":
				s = strings.Replace(s, strings.Repeat("a", 40), "aaaaaaa", 1)
			case "unmatched row":
				s = strings.Replace(s, "    ci_workflow: ci.yml\n", "    ci_workflow: ci.yml\n    # Deliberately change the layout.\n", 1)
			case "no manager":
				write(t, dir, "renovate.json", `{}`)
			case "self matched":
				s = strings.Replace(s, "    self: true\n    ref: HEAD", "    ci_workflow: ci.yml\n    ref: "+strings.Repeat("b", 40)+"\n    self: true", 1)
			}
			write(t, dir, "features/sources.yaml", s)
			fetch := func(context.Context, string, string) error {
				t.Fatal("fetched before rejecting unsupported catalogue")
				return nil
			}
			if err := prepare(context.Background(), dir, filepath.Join(t.TempDir(), "checkouts"), fetch); err == nil {
				t.Fatal("accepted unsupported catalogue")
			}
		})
	}
}

func TestFetchFailureStopsPreparation(t *testing.T) {
	dir := repository(t)
	catalogue(t, dir, strings.Repeat("a", 40))
	err := prepare(context.Background(), dir, filepath.Join(t.TempDir(), "checkouts"), func(context.Context, string, string) error {
		return fmt.Errorf("public source unavailable")
	})
	if err == nil || !strings.Contains(err.Error(), "public source unavailable") {
		t.Fatalf("fetch failure was lost: %v", err)
	}
}
