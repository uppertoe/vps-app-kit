package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// An app that still uses a name from before tenant was renamed team gets a
// migration diagnostic naming its replacement. The compiler refuses removed Go names.
func TestRetiredNamesWarnAndNeverFail(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"a function": {`import "github.com/uppertoe/vps-app-kit/gateway"
var _ = gateway.ValidTenant`, "gateway.ValidTeam"},
		"an aliased import": {`import gw "github.com/uppertoe/vps-app-kit/gateway"
var _ = gw.ErrBadTenant`, "gw.ErrBadTeam"},
		"a constant": {`import "github.com/uppertoe/vps-app-kit/ownership"
var _ = ownership.SettingTenant`, "ownership.SettingTeam"},
		"a method": {`import "github.com/uppertoe/vps-app-kit/ownership"
func f(p *ownership.Policy) bool { return p.Tenanted() }`, "TeamScoped"},
		"the identity's field": {`import "github.com/uppertoe/vps-app-kit/gateway"
func f(id gateway.Identity) string { return id.Tenant }`, "the field Tenant is now Team"},
		"a key in a literal": {`import "github.com/uppertoe/vps-app-kit/testkit"
var _ = testkit.Identity{Tenant: "a"}`, "the key Tenant is now Team"},
		"the old package": {`import "github.com/uppertoe/vps-app-kit/tenancy"
var _ = tenancy.FromEnv`, "package teams"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"+c.src+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := checkDeprecated(dir, &manifest.Manifest{})
			if err != nil {
				t.Fatal(err)
			}
			var msgs []string
			for _, f := range got {
				if f.rule != "deprecated" {
					t.Fatalf("rule %q", f.rule)
				}
				msgs = append(msgs, f.msg)
			}
			if !strings.Contains(strings.Join(msgs, "\n"), c.want) {
				t.Fatalf("no warning mentions %q: %v", c.want, msgs)
			}
		})
	}
}

// The new names, and a type of the app's own in a file that imports nothing
// of the kit's, draw no warning.
func TestNewNamesDrawNoWarning(t *testing.T) {
	dir := t.TempDir()
	src := map[string]string{
		"new.go": `package a
import "github.com/uppertoe/vps-app-kit/gateway"
var _ = gateway.ValidTeam
func f(id gateway.Identity) string { return id.Team }`,
		"own.go": `package a
type t struct{ Tenant string }
func g(x t) string { return x.Tenant }`,
	}
	for n, s := range src {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := checkDeprecated(dir, &manifest.Manifest{})
	if err != nil || len(got) != 0 {
		t.Fatalf("%v, %v", got, err)
	}
}

// Removed manifest keys are refused before linting can treat the app as unscoped.
func TestRetiredManifestKeysAreRefused(t *testing.T) {
	_, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\ntenancy: {label: Team}\nrecords:\n  - {table: a, label: A, owner: o, tenant: w, read: private, change: private}\n"))
	if err == nil || !strings.Contains(err.Error(), "use teams") {
		t.Fatalf("%v", err)
	}
}
