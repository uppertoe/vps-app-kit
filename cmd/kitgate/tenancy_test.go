package main

// Reviewer's tests for kitgate on an app that declares tenancy (Gas #59),
// written from the design before the build. They run the kitgate binary
// with a stand-in for docker on PATH, so they need no Docker:
//
//   - a tenanted app with -assertion other than enforce is refused, clearly
//     and before any stack is started;
//   - a tenanted app is started with GATEWAY_SENDS_TENANT=true, and an app
//     without tenancy is started exactly as before.
//
// kitgate learns of tenancy from the app's manifest (-manifest, app.yaml by
// default), as it already does for the roles. The app's routes and snippet
// are the starter's (testdata/tenancy). The second pair of tests needs the
// network for the gateway's snippets and the scaffold's renderer, and is
// skipped when kitgate could not fetch them.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const fakeDocker = `#!/bin/sh
FD="${FAKE_DIR:?}"
printf '%s\n' "$*" >> "$FD/docker.log"
case "$1" in
compose)
  f=""; prev=""
  for a in "$@"; do if [ "$prev" = "-f" ]; then f="$a"; fi; prev="$a"; done
  case " $* " in
    *" up "*) [ -n "$f" ] && cp "$f" "$FD/compose-up.yml"; echo "fake docker: compose up stops here" >&2; exit 1 ;;
    *" ls "*) echo "[]"; exit 0 ;;
  esac
  exit 0 ;;
run)
  last=""; for a in "$@"; do last="$a"; done
  if [ -f "$FD/answers/$last" ]; then cat "$FD/answers/$last"; exit 0; fi
  echo "fake docker: no answer for $*" >&2; exit 1 ;;
esac
exit 0
`

const tenancyAppYAML = `name: starterapp
title: Starter app
subdomain: starter
data_class: personal
roles:
  - name: admin
    label: Administrator
tenancy:
  label: Workspace
records:
  - table: notes
    label: Notes
    tenant: workspace
    read: public
    change: public
    reason: Shared within a workspace
`

const plainAppYAML = `name: starterapp
title: Starter app
subdomain: starter
data_class: personal
roles:
  - name: admin
    label: Administrator
records:
  - table: notes
    label: Notes
    read: public
    change: public
    reason: Shared with everyone
`

var kitgateBin string

func buildKitgate(t *testing.T) string {
	t.Helper()
	if kitgateBin != "" {
		return kitgateBin
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("needs Go on PATH")
	}
	bin := filepath.Join(os.TempDir(), "kitgate-tenancy-test-"+randHex(4))
	out, err := exec.Command(goBin, "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build kitgate: %v\n%s", err, out)
	}
	kitgateBin = bin
	return bin
}

func TestMain(m *testing.M) {
	code := m.Run()
	if kitgateBin != "" {
		os.Remove(kitgateBin)
	}
	os.Exit(code)
}

type gateRun struct {
	out, dockerLog, compose string
	code                    int
}

// runKitgate runs kitgate in a directory holding appYAML, with the fake
// docker first on PATH.
func runKitgate(t *testing.T, appYAML string, args ...string) gateRun {
	t.Helper()
	bin := buildKitgate(t)
	dir := t.TempDir()
	fake := filepath.Join(dir, "fake")
	answers := filepath.Join(fake, "answers")
	app := filepath.Join(dir, "app")
	for _, d := range []string{answers, app, filepath.Join(fake, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, src := range map[string]string{"-routes": "testdata/tenancy/routes.txt", "-caddy": "testdata/tenancy/starter.caddy"} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(answers, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fake, "bin", "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "app.yaml"), []byte(appYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"-image", "app:ci", "-matrix", "none"}, args...)...)
	cmd.Dir = app
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(fake, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "FAKE_DIR="+fake)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("kitgate did not finish:\n%s", out)
	}
	r := gateRun{out: string(out)}
	if ee, ok := err.(*exec.ExitError); ok {
		r.code = ee.ExitCode()
	}
	b, _ := os.ReadFile(filepath.Join(fake, "docker.log"))
	r.dockerLog = string(b)
	c, _ := os.ReadFile(filepath.Join(fake, "compose-up.yml"))
	r.compose = string(c)
	return r
}

var tenancyWord = regexp.MustCompile(`(?i)tenan|workspace`)

// A tenanted app needs the assertion enforced: in warn or off a request
// with no valid assertion would reach the app with no tenant. kitgate says
// so, and starts nothing.
func TestKitgateRefusesTenancyWithoutEnforce(t *testing.T) {
	for _, mode := range []string{"warn", "off"} {
		t.Run(mode, func(t *testing.T) {
			r := runKitgate(t, tenancyAppYAML, "-assertion", mode)
			if r.code == 0 {
				t.Fatalf("kitgate passed a tenanted app with -assertion %s:\n%s", mode, r.out)
			}
			if !strings.Contains(r.out, "enforce") || !tenancyWord.MatchString(r.out) {
				t.Errorf("the refusal does not say that a tenanted app needs -assertion enforce:\n%s", r.out)
			}
			if strings.Contains(r.dockerLog, " up ") || r.compose != "" {
				t.Errorf("kitgate started a stack before refusing:\n%s", r.dockerLog)
			}
		})
	}
}

// An app without tenancy may still run in warn: nothing about tenancy is
// said or refused.
func TestKitgateWarnWithoutTenancyUnchanged(t *testing.T) {
	r := runKitgate(t, plainAppYAML, "-assertion", "warn")
	if tenancyWord.MatchString(r.out) {
		t.Errorf("kitgate talked about tenancy for an app without it:\n%s", r.out)
	}
}

func needStack(t *testing.T, r gateRun) {
	t.Helper()
	if r.compose == "" {
		if strings.Contains(r.out, "fetching") {
			t.Skipf("kitgate could not fetch the gateway's snippets or the renderer (no network?):\n%s", r.out)
		}
		t.Fatalf("kitgate never reached compose up:\n%s", r.out)
	}
}

// appService returns the app service's block of the compose file.
func appService(compose string) string {
	i := strings.Index(compose, "\n  starterapp:\n")
	if i < 0 {
		return ""
	}
	rest := compose[i+1:]
	if j := regexp.MustCompile(`\n  [a-z0-9_-]+:\n`).FindStringIndex(rest[1:]); j != nil {
		return rest[:j[0]+1]
	}
	return rest
}

// A tenanted app is started with GATEWAY_SENDS_TENANT=true and enforce.
func TestKitgateStartsTenantedAppWithTheSetting(t *testing.T) {
	r := runKitgate(t, tenancyAppYAML)
	needStack(t, r)
	app := appService(r.compose)
	if app == "" {
		t.Fatalf("no starterapp service in the compose file:\n%s", r.compose)
	}
	for _, want := range []string{"GATEWAY_SENDS_TENANT=true", "GATEWAY_ASSERTION=enforce"} {
		if !strings.Contains(app, want) {
			t.Errorf("the app service lacks %s:\n%s", want, app)
		}
	}
}

// An app without tenancy is started without the setting, as before.
func TestKitgateStartsPlainAppWithoutTheSetting(t *testing.T) {
	r := runKitgate(t, plainAppYAML)
	needStack(t, r)
	if strings.Contains(r.compose, "GATEWAY_SENDS_TENANT") {
		t.Errorf("an app without tenancy was given GATEWAY_SENDS_TENANT:\n%s", appService(r.compose))
	}
}
