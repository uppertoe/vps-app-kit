package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The reusable app workflow names the kitlint and kitgate it runs (KIT_TOOLS)
// and the oldest kit an app may require (MIN_KIT). Every app's CI runs
// "go run ...@KIT_TOOLS", so a malformed value, or a minimum newer than the
// tools that enforce it, would fail every app at once. This test reads the
// workflow file itself, so the kit's own CI catches that before a release.
func TestAppWorkflowNamesWellFormedKitVersions(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/app-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	value := func(name string) string {
		m := regexp.MustCompile(`(?m)^\s*` + name + `:\s*(\S+)\s*$`).FindSubmatch(b)
		if m == nil {
			t.Fatalf("app-ci.yml does not set %s", name)
		}
		return string(m[1])
	}
	release := regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	tools, min := value("KIT_TOOLS"), value("MIN_KIT")
	for name, v := range map[string]string{"KIT_TOOLS": tools, "MIN_KIT": min} {
		if !release.MatchString(v) {
			t.Errorf("%s is %q; it must be a release tag such as v0.7.0", name, v)
		}
	}
	if semverLess(tools, min) {
		t.Errorf("KIT_TOOLS %s is older than MIN_KIT %s: the tools that enforce the minimum must be at least as new as it", tools, min)
	}
}

// The mutation job in app-ci.yml runs only when the caller asks for it and
// only on a pull request, and it can read the repository and nothing else.
func TestAppWorkflowMutationIsOptInAndReadOnly(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/app-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On struct {
			WorkflowCall struct {
				Inputs map[string]struct {
					Type    string `yaml:"type"`
					Default any    `yaml:"default"`
				} `yaml:"inputs"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
		Jobs map[string]struct {
			If          string            `yaml:"if"`
			Permissions map[string]string `yaml:"permissions"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	in, ok := wf.On.WorkflowCall.Inputs["mutation-on-access-changes"]
	if !ok || in.Type != "boolean" || in.Default != false {
		t.Errorf("the input mutation-on-access-changes must be a boolean that defaults to false: %+v", in)
	}
	job, ok := wf.Jobs["mutation"]
	if !ok {
		t.Fatal("app-ci.yml has no mutation job")
	}
	for _, want := range []string{"inputs.mutation-on-access-changes", "github.event_name == 'pull_request'"} {
		if !strings.Contains(job.If, want) {
			t.Errorf("the mutation job's condition %q does not require %s", job.If, want)
		}
	}
	if len(job.Permissions) != 1 || job.Permissions["contents"] != "read" {
		t.Errorf("the mutation job's permissions are %v; it needs contents: read and nothing more", job.Permissions)
	}
}

// The reusable app workflow checks the module cache against go.sum, which is
// the other half of refusing a vendor directory.
func TestAppWorkflowVerifiesModules(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/app-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*run:\s*go mod verify\s*$`).Match(b) {
		t.Fatal("app-ci.yml does not run go mod verify")
	}
}
