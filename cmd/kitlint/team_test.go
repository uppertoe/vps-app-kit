package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const teamPkgHdr = "package store\n"

// Each snippet is a way to choose a team the router did not verify, and each
// must be found, including the aliased and indirect forms. The first four
// are the independent review's dodges.
func TestTeamFlagsEveryWayToForgeATeam(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"testkit forge": {teamPkgHdr + `import ("context"; "github.com/uppertoe/vps-app-kit/testkit")
func f(ctx context.Context, team string) context.Context { return testkit.Identity{Tenant: team}.Context(ctx) }`, "testkit"},
		"testkit, aliased": {teamPkgHdr + `import tk "github.com/uppertoe/vps-app-kit/testkit"
var _ tk.Identity`, "testkit"},
		"dot gateway": {teamPkgHdr + `import ("context"; . "github.com/uppertoe/vps-app-kit/gateway")
func f(ctx context.Context, team string) context.Context { return WithIdentity(ctx, Identity{Tenant: team}) }`, "dot import"},
		"dot ownership": {teamPkgHdr + `import . "github.com/uppertoe/vps-app-kit/ownership"
var _ = Read`, "dot import"},
		"a driver the old list missed": {teamPkgHdr + `import "github.com/ncruces/go-sqlite3"
func f() { c, _ := sqlite3.Open("app.db"); _ = c }`, "not on the list"},
		"a query builder": {teamPkgHdr + `import sq "github.com/Masterminds/squirrel"
var _ = sq.Select`, "not on the list"},
		"a package that only looks like the app's": {teamPkgHdr + `import "example.org/app-evil/store"
var _ = store.X`, "not on the list"},
		"WithIdentity": {teamPkgHdr + `import ("context"; "github.com/uppertoe/vps-app-kit/gateway")
func f(ctx context.Context, team string) context.Context { return gateway.WithIdentity(ctx, gateway.Identity{Tenant: team}) }`, "WithIdentity"},
		"WithIdentity, aliased": {teamPkgHdr + `import ("context"; gw "github.com/uppertoe/vps-app-kit/gateway")
func f(ctx context.Context) { _ = gw.WithIdentity; _ = ctx }`, "WithIdentity"},
		"cgo": {"package store\n// #include <string.h>\nimport \"C\"\nfunc f() {}\n", "cgo"},
		"linkname without unsafe": {teamPkgHdr + `import _ "github.com/uppertoe/vps-app-kit/jobs"
//go:linkname mark github.com/uppertoe/vps-app-kit/internal/verified.Mark
func mark()`, "linkname"},
		"reflect": {teamPkgHdr + `import "reflect"
var _ = reflect.ValueOf`, "reflect"},
		"unsafe": {teamPkgHdr + `import "unsafe"
var _ unsafe.Pointer`, "unsafe"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := lintTeamSource("internal/store/store.go", []byte(c.src), "example.org/app")
			if err != nil {
				t.Fatal(err)
			}
			var msgs []string
			for _, f := range got {
				if f.rule != "team" {
					t.Fatalf("rule %q", f.rule)
				}
				msgs = append(msgs, f.msg)
			}
			if !strings.Contains(strings.Join(msgs, "\n"), c.want) {
				t.Fatalf("no finding mentions %q: %v", c.want, msgs)
			}
		})
	}
}

func TestTeamLeavesOrdinaryCodeAlone(t *testing.T) {
	for name, src := range map[string]string{
		"the app's own packages and the allowlist": teamPkgHdr + `import ("example.org/app/internal/store"; "github.com/uppertoe/vps-app-kit/ownership"; "github.com/uppertoe/vps-app-kit/gateway"; "gopkg.in/yaml.v3"; "golang.org/x/text/language"; "net/http")
var _ = store.X; var _ ownership.Set; var _ yaml.Node; var _ language.Tag
func f(r *http.Request) { _, _ = gateway.From(r.Context()) }`,
		"the app's own module root": teamPkgHdr + `import "example.org/app"
var _ = app.X`,
	} {
		got, err := lintTeamSource("x.go", []byte(src), "example.org/app")
		if err != nil || len(got) != 0 {
			t.Fatalf("%s: %v, %v", name, got, err)
		}
	}
}

const teamApp = `name: demo
title: Demo
subdomain: demo
data_class: personal
tenancy:
  label: Team
records:
  - table: requests
    label: Requests
    owner: author_email
    tenant: team
    read: private
    change: private
`

// Only an app that declares tenancy is held to it, tests and testdata are not
// shipped, and a finding fails the run.
func TestTeamAppliesOnlyToATenantedApp(t *testing.T) {
	src := teamPkgHdr + "import \"reflect\"\nvar _ = reflect.ValueOf\n"
	build := func(manifestText string) (string, *manifest.Manifest) {
		root := t.TempDir()
		files := map[string]string{
			"app.yaml": manifestText, "go.mod": "module example.org/app\n",
			"internal/store/s.go": src, "internal/store/s_test.go": src, "testdata/x.go": src,
		}
		for rel, b := range files {
			p := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		m, err := manifest.Parse([]byte(manifestText))
		if err != nil {
			t.Fatal(err)
		}
		return root, m
	}
	root, m := build("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n")
	if got, err := checkTeam(root, m); err != nil || len(got) != 0 {
		t.Fatalf("an app without tenancy: %v, %v", got, err)
	}
	root, m = build(teamApp)
	got, err := checkTeam(root, m)
	if err != nil || len(got) != 1 || got[0].rule != "team" {
		t.Fatalf("a tenanted app: %v, %v (tests and testdata are not shipped)", got, err)
	}
}
