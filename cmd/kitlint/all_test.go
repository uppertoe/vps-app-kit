package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const goodCompose = `services:
  demo:
    image: ghcr.io/acme/demo:sha-x
    user: "65532:65532"
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    read_only: true
    mem_limit: 128m
    pids_limit: 128
    healthcheck:
      test: ["CMD", "/app", "-healthcheck"]
`

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func demo() *manifest.Manifest { return &manifest.Manifest{Name: "demo"} }

func rules(fs []finding) string {
	var r []string
	for _, f := range fs {
		r = append(r, f.rule+": "+f.msg)
	}
	return strings.Join(r, "\n")
}

func TestCompose(t *testing.T) {
	root := t.TempDir()
	write(t, root, "deploy/apps/demo/docker-compose.yml", goodCompose)
	if fs := checkCompose(root, demo()); len(fs) != 0 {
		t.Fatalf("good compose flagged:\n%s", rules(fs))
	}
	for name, mutate := range map[string]func(string) string{
		"root user":     func(s string) string { return strings.Replace(s, `"65532:65532"`, `"0:0"`, 1) },
		"no cap_drop":   func(s string) string { return strings.Replace(s, "cap_drop: [ALL]\n", "", 1) },
		"writable root": func(s string) string { return strings.Replace(s, "read_only: true", "read_only: false", 1) },
		"no mem limit":  func(s string) string { return strings.Replace(s, "mem_limit: 128m\n", "", 1) },
		"port":          func(s string) string { return s + "    ports: [\"8080:8080\"]\n" },
		"host network":  func(s string) string { return s + "    network_mode: host\n" },
		"extra network": func(s string) string { return s + "    networks: [other]\n" },
		"dev auth":      func(s string) string { return s + "    environment:\n      DEV_AUTH: \"1\"\n" },
		"renamed":       func(s string) string { return strings.Replace(s, "  demo:", "  web:", 1) },
		"docker socket": func(s string) string { return s + "    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n" },
		"host path":     func(s string) string { return s + "    volumes:\n      - /etc:/host-etc:ro\n" },
		"bind mount": func(s string) string {
			return s + "    volumes:\n      - type: bind\n        source: ./x\n        target: /x\n"
		},
		"cap_add":     func(s string) string { return s + "    cap_add: [SYS_ADMIN]\n" },
		"userns host": func(s string) string { return s + "    userns_mode: host\n" },
		"seccomp off": func(s string) string {
			return strings.Replace(s, `["no-new-privileges:true"]`, `["no-new-privileges:true", "seccomp:unconfined"]`, 1)
		},
		"nnp false": func(s string) string {
			return strings.Replace(s, `["no-new-privileges:true"]`, `["no-new-privileges:true", "no-new-privileges:false"]`, 1)
		},
		"external net": func(s string) string { return s + "networks:\n  other:\n    external: true\n" },
	} {
		write(t, root, "deploy/apps/demo/docker-compose.yml", mutate(goodCompose))
		if fs := checkCompose(root, demo()); len(fs) == 0 {
			t.Errorf("%s: not flagged", name)
		}
	}
}

// Files the host produces reach the app through an external named volume
// that the platform creates, mounted read-only, which passes; a read-only
// host path is refused all the same, with the recipe named.
func TestHostFilesThroughAnExternalVolume(t *testing.T) {
	root := t.TempDir()
	write(t, root, "deploy/apps/demo/docker-compose.yml", goodCompose+
		"    volumes:\n      - demo_data:/data\n      - evidence:/evidence:ro\nvolumes:\n  demo_data:\n  evidence:\n    name: demo-evidence\n    external: true\n")
	if fs := checkCompose(root, demo()); len(fs) != 0 {
		t.Fatalf("an external volume mounted read-only was flagged:\n%s", rules(fs))
	}
	write(t, root, "deploy/apps/demo/docker-compose.yml", goodCompose+"    volumes:\n      - /var/lib/vps-evidence/demo:/evidence:ro\n")
	if got := rules(checkCompose(root, demo())); !strings.Contains(got, "mounts a host path") || !strings.Contains(got, "Reading files the host produces") {
		t.Fatalf("a read-only host path:\n%s", got)
	}
}

func TestEnvExample(t *testing.T) {
	root := t.TempDir()
	write(t, root, "deploy/apps/demo/.env.example", "PUBLIC_URL=https://x\nSMTP_PASS=CHANGE_ME\nAPI_KEY=\n#SECRET_TOKEN=CHANGE_ME\n")
	if fs := checkEnvExample(root, demo()); len(fs) != 0 {
		t.Fatalf("good example flagged:\n%s", rules(fs))
	}
	write(t, root, "deploy/apps/demo/.env.example", "SMTP_PASS=hunter2-real\nDEV_AUTH=1\n")
	if fs := checkEnvExample(root, demo()); len(fs) != 2 {
		t.Fatalf("want 2 findings:\n%s", rules(fs))
	}
}

func TestDocs(t *testing.T) {
	root := t.TempDir()
	write(t, root, "design-docs/_index.md", "---\ntitle: Demo\nsummary: s\nstatus: live\ncontact: c\ndecided-by: d\n---\n\nBody with [a page](page.md).\n")
	write(t, root, "design-docs/page.md", "---\ntitle: Page\n---\n\nText.\n")
	if fs := must(checkDocs(root, demo())); len(fs) != 0 {
		t.Fatalf("good docs flagged:\n%s", rules(fs))
	}
	write(t, root, "design-docs/page.md", "---\ntitle: Page\n---\n\nSet ANTHROPIC_API_KEY and see [x](missing.md). 123e4567-e89b-12d3-a456-426614174000\n")
	write(t, root, "design-docs/_index.md", "---\ntitle: Demo\nstatus: draft\n---\n")
	got := rules(must(checkDocs(root, demo())))
	for _, want := range []string{"secret setting", "GUID", "missing.md", "status must be", "needs summary", "body text"} {
		if !strings.Contains(got, want) {
			t.Errorf("no finding mentioning %q:\n%s", want, got)
		}
	}
}

func TestDockerfile(t *testing.T) {
	root := t.TempDir()
	good := "# Never add -tags dev\nFROM golang:1.27@sha256:" + strings.Repeat("a", 64) + " AS build\nRUN go build ./cmd/server\nFROM gcr.io/distroless/static@sha256:" + strings.Repeat("b", 64) + "\nCOPY --from=build /out /app\n"
	write(t, root, "Dockerfile", good)
	if fs := checkDockerfile(root, demo()); len(fs) != 0 {
		t.Fatalf("good Dockerfile flagged:\n%s", rules(fs))
	}
	write(t, root, "Dockerfile", "FROM golang:1.27 AS build\nRUN go build -tags dev ./cmd/server\n")
	if fs := checkDockerfile(root, demo()); len(fs) != 2 {
		t.Fatalf("want an unpinned base and the dev tag:\n%s", rules(fs))
	}
}

// The independent review made a program that ships believe it is a test with
// a linker flag, or ran a test binary as the app. The Dockerfile, the
// Makefile and the workflows refuse both, however the command is spelled or
// split over lines, and the Dockerfile refuses the tag that lets testkit mark
// a team.
func TestTestBuildsAreRefused(t *testing.T) {
	pin := "FROM golang:1.27@sha256:" + strings.Repeat("a", 64) + " AS build\n"
	sha := strings.Repeat("c", 40)
	for name, c := range map[string]struct{ file, body, rule string }{
		"ldflags -X testing":    {"Dockerfile", pin + "RUN go build -ldflags \"-s -X testing.testBinary=1\" ./cmd/server\n", "dockerfile"},
		"ldflags quoted":        {"Dockerfile", pin + "RUN go build -ldflags='-X \"testing.testBinary=1\"' ./cmd/server\n", "dockerfile"},
		"ldflags -X=":           {"Dockerfile", pin + "RUN go build -ldflags=-X=testing.testBinary=1 ./cmd/server\n", "dockerfile"},
		"ldflags over lines":    {"Dockerfile", pin + "RUN go build \\\n  -ldflags \"-X testing.testBinary=1\" \\\n  ./cmd/server\n", "dockerfile"},
		"go test -c":            {"Dockerfile", pin + "RUN go test -c -o /app ./cmd/server\n", "dockerfile"},
		"go test -race -c":      {"Dockerfile", pin + "RUN go test -race -c -o /app ./cmd/server\n", "dockerfile"},
		"go test -c over lines": {"Dockerfile", pin + "RUN go test \\\n  -c -o /app .\n", "dockerfile"},
		"the kittest tag":       {"Dockerfile", pin + "RUN go build -tags kittest ./cmd/server\n", "dockerfile"},
		"Makefile ldflags":      {"Makefile", "LDFLAGS := -X testing.testBinary=1\nbuild:\n\tgo build -ldflags \"$(LDFLAGS)\" ./cmd/server\n", "makefile"},
		"Makefile go test -c":   {"Makefile", "build:\n\tgo test -c -o app .\n", "makefile"},
		"workflow go test -c":   {".github/workflows/ci.yml", "on: [push]\npermissions: {}\njobs:\n  ci:\n    runs-on: x\n    steps:\n      - uses: acme/a@" + sha + "\n      - run: go test -c ./...\n", "workflow"},
		"workflow ldflags":      {".github/workflows/ci.yml", "on: [push]\npermissions: {}\njobs:\n  ci:\n    runs-on: x\n    steps:\n      - uses: acme/a@" + sha + "\n      - run: go build -ldflags '-X testing.testBinary=1' ./...\n", "workflow"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, c.file, c.body)
			var fs []finding
			switch c.rule {
			case "dockerfile":
				fs = checkDockerfile(root, demo())
			case "makefile":
				fs = checkMakefile(root, demo())
			default:
				fs = checkWorkflows(root, demo())
			}
			found := false
			for _, f := range fs {
				if f.rule == c.rule && (strings.Contains(f.msg, "testing") || strings.Contains(f.msg, "go test -c") || strings.Contains(f.msg, "kittest")) {
					found = true
				}
			}
			if !found {
				t.Fatalf("not refused:\n%s", rules(fs))
			}
		})
	}
	// Ordinary builds, and the test command an app is told to run, pass.
	root := t.TempDir()
	write(t, root, "Dockerfile", pin+"RUN go build -ldflags \"-s -w -X main.version=1\" ./cmd/server\n")
	write(t, root, "Makefile", "test:\n\tgo test -race -count=1 -tags kittest -cover ./...\n")
	if fs := append(checkDockerfile(root, demo()), checkMakefile(root, demo())...); len(fs) != 0 {
		t.Fatalf("ordinary build flagged:\n%s", rules(fs))
	}
}

func TestWorkflows(t *testing.T) {
	root := t.TempDir()
	sha := strings.Repeat("c", 40)
	write(t, root, ".github/workflows/ci.yml", "on: [push]\npermissions: {}\njobs:\n  ci:\n    uses: acme/kit/.github/workflows/app-ci.yml@"+sha+"\n")
	if fs := checkWorkflows(root, demo()); len(fs) != 0 {
		t.Fatalf("good workflow flagged:\n%s", rules(fs))
	}
	write(t, root, ".github/workflows/ci.yml", "on:\n  pull_request_target:\npermissions: write-all\njobs:\n  a:\n    steps:\n      - uses: actions/checkout@v4\n")
	got := rules(checkWorkflows(root, demo()))
	for _, want := range []string{"pull_request_target", "write-all", "full commit SHA"} {
		if !strings.Contains(got, want) {
			t.Errorf("no finding mentioning %q:\n%s", want, got)
		}
	}
}

func TestVendor(t *testing.T) {
	root := t.TempDir()
	body := "console.log(1)"
	write(t, root, "internal/web/static/js/vendor/x.min.js", body)
	entry := `{"files":[{"path":"vendor/x.min.js","package":"x","version":"1.2.3","file":"/dist/x.min.js","url":"https://cdn.jsdelivr.net/npm/x@1.2.3/dist/x.min.js","sha256":"` + sum([]byte(body)) + `"}]}`
	write(t, root, "internal/web/static/js/VENDOR.json", entry)
	if fs := checkVendor(root, false); len(fs) != 0 {
		t.Fatalf("good vendor flagged:\n%s", rules(fs))
	}
	write(t, root, "internal/web/static/js/vendor/x.min.js", body+";evil()")
	write(t, root, "internal/web/static/js/vendor/y.min.js", "unlisted")
	if fs := checkVendor(root, false); len(fs) != 2 {
		t.Fatalf("want a hash mismatch and an unlisted file:\n%s", rules(fs))
	}
	write(t, root, "internal/web/static/js/VENDOR.json", strings.Replace(entry, "x@1.2.3", "x@latest", 1))
	if fs := checkVendor(root, false); !strings.Contains(rules(fs), "exact version") {
		t.Fatalf("a floating version was accepted:\n%s", rules(fs))
	}
}

func TestGoMod(t *testing.T) {
	root := t.TempDir()
	m := &manifest.Manifest{Name: "demo", Libraries: []manifest.Library{{Module: "gopkg.in/yaml.v3", Purpose: "reads the brand file"}}}
	good := "module x\n\ngo 1.26\n\nrequire (\n\tgithub.com/uppertoe/vps-app-kit v0.7.0\n\tgopkg.in/yaml.v3 v3.0.1\n)\n\nrequire golang.org/x/sys v0.1.0 // indirect\n"
	write(t, root, "go.mod", good)
	if fs := checkGoMod(root, m, "v0.7.0"); len(fs) != 0 {
		t.Fatalf("good go.mod flagged:\n%s", rules(fs))
	}
	write(t, root, "go.mod", good+"\nrequire github.com/aws/aws-sdk-go-v2 v1.30.0\n")
	if got := rules(checkGoMod(root, m, "")); !strings.Contains(got, "aws-sdk-go-v2 is a direct dependency") {
		t.Fatalf("an undeclared library passed:\n%s", got)
	}
	write(t, root, "go.mod", good+"\nreplace github.com/uppertoe/vps-app-kit => ../fork\n")
	if got := rules(checkGoMod(root, m, "")); !strings.Contains(got, "must not be replaced") {
		t.Fatalf("a replaced kit passed:\n%s", got)
	}
	write(t, root, "go.mod", strings.Replace(good, "v0.7.0", "v0.4.0", 1))
	if got := rules(checkGoMod(root, m, "v0.7.0")); !strings.Contains(got, "older than v0.7.0") {
		t.Fatalf("an old kit passed:\n%s", got)
	}
	for _, c := range []struct {
		a, b string
		less bool
	}{{"v0.4.0", "v0.7.0", true}, {"v0.7.0", "v0.7.0", false}, {"v0.10.0", "v0.7.0", false}, {"v0.7.1-0.2026", "v0.7.1", true}} {
		if semverLess(c.a, c.b) != c.less {
			t.Errorf("semverLess(%s, %s) != %v", c.a, c.b, c.less)
		}
	}
}

func TestDeclarationPresent(t *testing.T) {
	root := t.TempDir()
	if w := checkDeclarationPresent(root); len(w) != 1 || w[0].rule != "declaration" {
		t.Fatalf("expected one declaration warning, got %v", w)
	}
	if err := os.MkdirAll(filepath.Join(root, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, declarationRel), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := checkDeclarationPresent(root); len(w) != 0 {
		t.Fatalf("expected no warning once the file exists, got %v", w)
	}
}

func TestCheckOwnKeyMount(t *testing.T) {
	m := &manifest.Manifest{Name: "notes"}
	write := func(t *testing.T, compose string) string {
		t.Helper()
		root := t.TempDir()
		dir := filepath.Join(root, "deploy", "apps", "notes")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}
	for name, c := range map[string]struct {
		compose string
		warn    bool
	}{
		"short syntax": {"services:\n  notes:\n    volumes:\n      - notes_data:/data\n      - ../auth/signing-keys.pub:/etc/vps-auth/signing-keys.pub:ro\n", true},
		"long syntax":  {"services:\n  notes:\n    volumes:\n      - type: bind\n        source: ../auth/signing-keys.pub\n        target: /etc/vps-auth/signing-keys.pub\n", true},
		"none":         {"services:\n  notes:\n    volumes:\n      - notes_data:/data\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := checkOwnKeyMount(write(t, c.compose), m)
			if (len(w) == 1 && w[0].rule == "signed-identity") != c.warn || (!c.warn && len(w) != 0) {
				t.Fatalf("%+v, want a warning: %v", w, c.warn)
			}
		})
	}
}

// The independent review of the verified-team change found each of these
// ways to build the kittest marker into a program that ships. Every one must
// be refused, and the go test command an app is told to run must pass.
func TestKittestRefusedWhereAProgramIsBuilt(t *testing.T) {
	pin := "FROM golang:1.27@sha256:" + strings.Repeat("a", 64) + " AS build\n"
	sha := strings.Repeat("c", 40)
	wf := func(step string) string {
		return "on: [push]\npermissions: {}\njobs:\n  ci:\n    runs-on: x\n    steps:\n      - uses: acme/a@" + sha + "\n" + step
	}
	for name, c := range map[string]struct{ file, body, rule string }{
		"Dockerfile ARG variable":    {"Dockerfile", pin + "ARG T=kittest\nRUN go build -tags $T ./cmd/server\n", "dockerfile"},
		"Dockerfile quoted tag list": {"Dockerfile", pin + "RUN go build -tags \"x kittest\" ./cmd/server\n", "dockerfile"},
		"Makefile export GOFLAGS":    {"Makefile", "export GOFLAGS=-tags=kittest\nbuild:\n\tgo build ./cmd/server\n", "makefile"},
		"Makefile go build -tags":    {"Makefile", "build:\n\tgo build -tags kittest -o app ./cmd/server\n", "makefile"},
		"Makefile after go test":     {"Makefile", "build:\n\tgo test ./... && go build -tags kittest ./cmd/server\n", "makefile"},
		"workflow go build -tags":    {".github/workflows/ci.yml", wf("      - run: go build -tags kittest -o app ./cmd/server\n"), "workflow"},
		"workflow env GOFLAGS":       {".github/workflows/ci.yml", strings.Replace(wf("      - run: go build -o app ./cmd/server\n"), "jobs:", "env:\n  GOFLAGS: -tags=kittest\njobs:", 1), "workflow"},
		"goreleaser":                 {".goreleaser.yaml", "builds:\n  - flags:\n      - -tags=kittest\n", "build"},
		"go.env":                     {"go.env", "GOFLAGS=-tags=kittest\n", "build"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, c.file, c.body)
			var fs []finding
			switch c.rule {
			case "dockerfile":
				fs = checkDockerfile(root, demo())
			case "makefile":
				fs = checkMakefile(root, demo())
			case "build":
				fs = checkBuildInputs(root, demo())
			default:
				fs = checkWorkflows(root, demo())
			}
			for _, f := range fs {
				if f.rule == c.rule && strings.Contains(f.msg, "kittest") {
					return
				}
			}
			t.Fatalf("not refused:\n%s", rules(fs))
		})
	}
	for name, c := range map[string]struct{ file, body, rule string }{
		"Makefile go test -o":            {"Makefile", "test:\n\tgo test -tags kittest -o app ./...\n", "makefile"},
		"Makefile go test -o=":           {"Makefile", "test:\n\tgo test -tags=kittest -o=app ./...\n", "makefile"},
		"Makefile go test -exec":         {"Makefile", "test:\n\tgo test -tags kittest -exec ./runner ./...\n", "makefile"},
		"Makefile go test --exec":        {"Makefile", "test:\n\tgo test --tags=kittest --exec=./runner ./...\n", "makefile"},
		"Makefile -o after other flags":  {"Makefile", "test:\n\tgo test -race -count=1 -tags kittest -cover -o app ./...\n", "makefile"},
		"workflow go test -o":            {".github/workflows/ci.yml", wf("      - run: go test -tags kittest -o app ./...\n"), "workflow"},
		"workflow go test -exec":         {".github/workflows/ci.yml", wf("      - run: go test -tags kittest -exec ./runner ./...\n"), "workflow"},
		"Makefile quoted -o":             {"Makefile", "test:\n\tgo test -tags kittest \"-o\" bin ./...\n", "makefile"},
		"Makefile single-quoted -o":      {"Makefile", "test:\n\tgo test -tags kittest '-o' bin ./...\n", "makefile"},
		"Makefile quoted -o=bin":         {"Makefile", "test:\n\tgo test -tags kittest \"-o=bin\" ./...\n", "makefile"},
		"Makefile quoted -exec=sh":       {"Makefile", "test:\n\tgo test -tags kittest '-exec=sh' ./...\n", "makefile"},
		"Makefile -o with quoted value":  {"Makefile", "test:\n\tgo test -tags kittest -o\"bin\" ./...\n", "makefile"},
		"Makefile -toolexec":             {"Makefile", "test:\n\tgo test -tags kittest -toolexec ./wrap ./...\n", "makefile"},
		"Makefile -toolexec=":            {"Makefile", "test:\n\tgo test -tags kittest -toolexec=./wrap ./...\n", "makefile"},
		"Makefile --toolexec quoted":     {"Makefile", "test:\n\tgo test -tags kittest \"--toolexec=./wrap\" ./...\n", "makefile"},
		"workflow go test -o, continued": {".github/workflows/ci.yml", wf("      - run: |\n          go test -tags kittest \\\n            -o app ./...\n"), "workflow"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, c.file, c.body)
			fs := checkMakefile(root, demo())
			if c.rule == "workflow" {
				fs = checkWorkflows(root, demo())
			}
			for _, f := range fs {
				if f.rule == c.rule && strings.Contains(f.msg, "kittest") {
					return
				}
			}
			t.Fatalf("not refused:\n%s", rules(fs))
		})
	}
	root := t.TempDir()
	write(t, root, "Makefile", "test:\n\tgo test -race -tags kittest ./...\n")
	write(t, root, ".github/workflows/ci.yml", wf("      - run: go test -tags kittest ./...\n"))
	write(t, root, "Makefile", "test:\n\tgo test -race -tags kittest -run \"TestX -o y\" -overlay o.json -outputdir out ./...\n")
	if fs := checkMakefile(root, demo()); len(fs) != 0 {
		t.Fatalf("a quoted argument or -overlay flagged:\n%s", rules(fs))
	}
	write(t, root, "Makefile", "test:\n\tgo test -race -tags kittest ./...\n")
	if fs := append(checkMakefile(root, demo()), checkWorkflows(root, demo())...); len(fs) != 0 {
		t.Fatalf("go test -tags kittest flagged:\n%s", rules(fs))
	}
}

// kitlint skips vendor, so an app may not keep one: an edited vendored copy
// of the kit could mark a team and nothing would look at it.
func TestAppMayNotKeepAVendorDirectory(t *testing.T) {
	root := t.TempDir()
	if fs := checkGoVendor(root, demo()); len(fs) != 0 {
		t.Fatalf("no vendor directory flagged:\n%s", rules(fs))
	}
	write(t, root, "vendor/modules.txt", "# github.com/uppertoe/vps-app-kit v0.0.0\n")
	if fs := checkGoVendor(root, demo()); len(fs) != 1 || fs[0].rule != "vendor" {
		t.Fatalf("vendor directory not refused:\n%s", rules(fs))
	}
}
