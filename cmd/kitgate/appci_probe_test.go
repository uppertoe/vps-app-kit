package main

// Reviewer's tests for the locked-down probe in the reusable workflow
// app-ci.yml on an app that declares teams (Gas #59), written from the
// design before the build. They run the step's own script with stand-ins
// for docker and curl, in a directory laid out as an app's checkout:
//
//   - a team-scoped app is started with GATEWAY_SENDS_TENANT=true,
//     GATEWAY_ASSERTION=enforce and GATEWAY_SIGNING_KEYS_FILE naming the dev
//     key set, which is mounted into the container;
//   - without testdata/dev-signing-keys.pub the step fails, naming the file,
//     before starting the app;
//   - an app without teams is started exactly as before.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const probeStep = "Run it locked down and probe it"

const fakeProbeDocker = `#!/bin/sh
FD="${FAKE_DIR:?}"
printf '%s\n' "$*" >> "$FD/docker.log"
case "$1" in
run) printf '%s\n' "$@" > "$FD/run.args"; echo cafe; exit 0 ;;
exec)
  case " $* " in
    *" -routes "*) printf 'GET /notes role user\nGET /healthz public (health)\n'; exit 0 ;;
  esac
  exit 0 ;;
inspect) echo 10001; exit 0 ;;
esac
exit 0
`

const fakeCurl = `#!/bin/sh
for a in "$@"; do last="$a"; done
case "$last" in */dev/identity) printf 404 ;; *) printf 401 ;; esac
`

func workflowStep(t *testing.T, file, name string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	for _, j := range wf.Jobs {
		for _, s := range j.Steps {
			if s.Name == name {
				return s.Run
			}
		}
	}
	t.Fatalf("%s has no step named %q", file, name)
	return ""
}

type probeRun struct {
	out     string
	ok      bool
	runArgs []string
	app     string
}

func runProbe(t *testing.T, appYAML string, withKeys bool) probeRun {
	t.Helper()
	script := workflowStep(t, "../../.github/workflows/app-ci.yml", probeStep)
	dir := t.TempDir()
	app := filepath.Join(dir, "app")
	fake := filepath.Join(dir, "fake")
	for _, d := range []string{filepath.Join(app, "testdata"), filepath.Join(fake, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	must := func(p, s string, mode os.FileMode) {
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	must(filepath.Join(app, "app.yaml"), appYAML, 0o644)
	if withKeys {
		must(filepath.Join(app, "testdata", "dev-signing-keys.pub"), "# dev\nGAhHCR-M_vl5EyMv6TYEJW-R6VEaML-EVnIVasySajc H_bOCTlT8ouOA6aNL9KS2hSgCQPxrgRy_FbyQVf74V4\n", 0o644)
	}
	must(filepath.Join(fake, "bin", "docker"), fakeProbeDocker, 0o755)
	must(filepath.Join(fake, "bin", "curl"), fakeCurl, 0o755)
	must(filepath.Join(fake, "bin", "sleep"), "#!/bin/sh\nexit 0\n", 0o755)
	cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", script)
	cmd.Dir = app
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(fake, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_DIR="+fake, "GITHUB_TEAM="+app)
	out, err := cmd.CombinedOutput()
	r := probeRun{out: string(out), ok: err == nil, app: app}
	if b, err := os.ReadFile(filepath.Join(fake, "run.args")); err == nil {
		r.runArgs = strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	return r
}

// env returns the value the docker run arguments give a setting, by -e or
// --env, and whether they give it at all.
func (r probeRun) env(name string) (string, bool) {
	for i, a := range r.runArgs {
		v := a
		if (a == "-e" || a == "--env") && i+1 < len(r.runArgs) {
			v = r.runArgs[i+1]
		} else if s, ok := strings.CutPrefix(a, "--env="); ok {
			v = s
		} else {
			continue
		}
		if k, val, ok := strings.Cut(v, "="); ok && k == name {
			return val, true
		}
	}
	return "", false
}

// mountTarget returns where in the container the arguments mount a host
// path ending in suffix, by -v, --volume or --mount.
func (r probeRun) mountTarget(suffix string) string {
	for i, a := range r.runArgs {
		v := ""
		switch {
		case (a == "-v" || a == "--volume" || a == "--mount") && i+1 < len(r.runArgs):
			v = r.runArgs[i+1]
		case strings.HasPrefix(a, "--volume="), strings.HasPrefix(a, "--mount="):
			_, v, _ = strings.Cut(a, "=")
		default:
			continue
		}
		if strings.Contains(v, "type=") {
			var src, dst string
			for _, kv := range strings.Split(v, ",") {
				k, val, _ := strings.Cut(kv, "=")
				switch k {
				case "source", "src":
					src = val
				case "target", "destination", "dst":
					dst = val
				}
			}
			if strings.HasSuffix(src, suffix) {
				return dst
			}
			continue
		}
		parts := strings.Split(v, ":")
		if len(parts) >= 2 && strings.HasSuffix(parts[0], suffix) {
			return parts[1]
		}
	}
	return ""
}

func TestProbeStartsATeamScopedAppWithTheSettings(t *testing.T) {
	r := runProbe(t, teamsAppYAML, true)
	if !r.ok {
		t.Fatalf("the probe failed on a team-scoped app with the dev key set:\n%s", r.out)
	}
	if v, _ := r.env("GATEWAY_SENDS_TENANT"); v != "true" {
		t.Errorf("GATEWAY_SENDS_TENANT is %q, want true: %q", v, r.runArgs)
	}
	if v, _ := r.env("GATEWAY_ASSERTION"); v != "enforce" {
		t.Errorf("GATEWAY_ASSERTION is %q, want enforce: %q", v, r.runArgs)
	}
	keys, _ := r.env("GATEWAY_SIGNING_KEYS_FILE")
	target := r.mountTarget("testdata/dev-signing-keys.pub")
	if keys == "" || target == "" || keys != target {
		t.Errorf("GATEWAY_SIGNING_KEYS_FILE is %q, and the dev key set is mounted at %q; they must be the same file: %q", keys, target, r.runArgs)
	}
}

func TestProbeFailsClearlyWithoutTheDevKeySet(t *testing.T) {
	r := runProbe(t, teamsAppYAML, false)
	if r.ok {
		t.Fatalf("the probe passed a team-scoped app with no dev key set:\n%s", r.out)
	}
	if !strings.Contains(r.out, "dev-signing-keys.pub") {
		t.Errorf("the failure does not name testdata/dev-signing-keys.pub:\n%s", r.out)
	}
	if r.runArgs != nil {
		t.Errorf("the app was started before the key set was checked: %q", r.runArgs)
	}
}

// An app without teams runs as before: none of the three settings, no
// key set mounted, and no need for testdata/.
func TestProbeWithoutTeamsUnchanged(t *testing.T) {
	r := runProbe(t, plainAppYAML, false)
	if !r.ok {
		t.Fatalf("the probe failed on an app without teams:\n%s", r.out)
	}
	for _, k := range []string{"GATEWAY_SENDS_TENANT", "GATEWAY_ASSERTION", "GATEWAY_SIGNING_KEYS_FILE"} {
		if _, ok := r.env(k); ok {
			t.Errorf("an app without teams was given %s: %q", k, r.runArgs)
		}
	}
	if v, _ := r.env("PUBLIC_URL"); v != "https://app.example.org" {
		t.Errorf("PUBLIC_URL is %q: %q", v, r.runArgs)
	}
	for _, a := range r.runArgs {
		if strings.Contains(a, "signing-keys") {
			t.Errorf("an app without teams had a key set mounted: %q", r.runArgs)
		}
	}
}

// An app from before the rename still says tenancy in app.yaml, and the probe
// must start it with the team settings, or the app refuses to start.
func TestProbeStartsAnAppThatStillSaysTenancy(t *testing.T) {
	r := runProbe(t, strings.Replace(teamsAppYAML, "teams:", "tenancy:", 1), true)
	if !r.ok {
		t.Fatalf("the probe failed on an app that declares tenancy:\n%s", r.out)
	}
	if v, _ := r.env("GATEWAY_SENDS_TENANT"); v != "true" {
		t.Errorf("GATEWAY_SENDS_TENANT is %q, want true: %q", v, r.runArgs)
	}
	if v, _ := r.env("GATEWAY_ASSERTION"); v != "enforce" {
		t.Errorf("GATEWAY_ASSERTION is %q, want enforce: %q", v, r.runArgs)
	}
}
