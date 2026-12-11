package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// The names that the rename from tenant and workspace to team retired. The
// kit removed these aliases in v0.30.0. Diagnostics still name replacements
// for apps upgrading from an earlier version; Go compilation enforces removal.
//
// kitlint has no type information, so the checks go by names and imports. A
// name of the kit's own packages is matched exactly. A method or field is
// matched by its name in a file that imports one of those packages, and a
// warning that does not apply to the app's own type can be ignored.

const retiredIn = "v0.30.0"

// retiredPackages are the kit packages with retired names, by the import
// path's last element.
var retiredPackages = map[string]string{
	"gateway":   kitModule + "/gateway",
	"ownership": kitModule + "/ownership",
	"jobs":      kitModule + "/jobs",
	"mail":      kitModule + "/mail",
	"manifest":  kitModule + "/manifest",
	"seed":      kitModule + "/seed",
	"testkit":   kitModule + "/testkit",
	"teams":     kitModule + "/teams",
}

// retiredNames are the retired exported names of each package, with what
// replaces each.
var retiredNames = map[string]map[string]string{
	kitModule + "/gateway": {
		"ValidTenant": "ValidTeam", "TenantRe": "TeamRe", "ErrBadTenant": "ErrBadTeam", "ErrNoTenantKey": "ErrNoTeamKey",
		"RequireTenancy": "RequireTeams", "TenancyRequired": "TeamsRequired", "EnvSendsTenant": "EnvSendsTeam",
	},
	kitModule + "/ownership": {"SettingTenant": "SettingTeam", "ErrNoTenant": "ErrNoTeam", "ErrNotTenanted": "ErrNotTeamScoped"},
	kitModule + "/jobs":      {"CancelTenant": "CancelTeam"},
	kitModule + "/mail":      {"HeaderTenant": "HeaderTeam"},
	kitModule + "/manifest":  {"Tenancy": "Teams"},
	kitModule + "/testkit":   {"TenantA": "TeamA", "TenantB": "TeamB"},
	kitModule + "/teams":     {"EnvTokenTenant": "EnvToken", "PathUsageTenant": "PathUsage", "PathExpireTenant": "PathExpire"},
}

// retiredMethods are the retired methods, by name on any value.
var retiredMethods = map[string]string{
	"Tenanted": "TeamScoped", "TenantKey": "TeamKey", "CreateForTenant": "CreateFor in the verified team file",
	"CreateUnderForTenant": "CreateUnderFor in the verified team file", "ExpireTenant": "ExpireTeam", "Tenant": "Team",
}

// retiredFields are the retired fields and keys of the kit's structs.
var retiredFields = map[string]string{"Tenant": "Team", "Tenants": "Teams", "Tenancy": "Teams"}

const tenancyPkg = kitModule + "/tenancy"

// checkDeprecated returns warnings for each use of a retired name, in Go
// code and tests, and for each retired key in app.yaml.
func checkDeprecated(root string, m *manifest.Manifest) ([]finding, error) {
	var out []finding
	for _, k := range m.Deprecated {
		switch k {
		case "tenancy":
			out = append(out, finding{"app.yaml", "deprecated", "tenancy was removed in " + retiredIn + "; use teams"})
		case "tenant":
			out = append(out, finding{"app.yaml", "deprecated", "a record's tenant key was removed in " + retiredIn + "; the team file isolates each record"})
		}
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata":
				if path != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		fs, err := lintDeprecatedFile(path, rel)
		if err != nil {
			return err
		}
		out = append(out, fs...)
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].pos < out[j].pos })
	return out, err
}

func lintDeprecatedFile(path, rel string) ([]finding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []finding
	add := func(n ast.Node, old, now string) {
		pos := fset.Position(n.Pos())
		pos.Filename = rel
		out = append(out, finding{pos.String(), "deprecated", old + " is now " + now + "; the old name was removed in " + retiredIn})
	}
	names := map[string]string{} // local name to import path, for the kit's packages
	usesKit := false
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if p == tenancyPkg {
			add(imp, "package tenancy", "package teams")
		}
		for last, full := range retiredPackages {
			if p == full {
				name := last
				if imp.Name != nil {
					name = imp.Name.Name
				}
				names[name] = full
				usesKit = true
			}
		}
	}
	if !usesKit {
		return out, nil
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok {
				if now, ok := retiredNames[names[x.Name]][n.Sel.Name]; ok {
					add(n, x.Name+"."+n.Sel.Name, x.Name+"."+now)
					return true
				}
			}
			// A retired method or field on any value of the kit's types.
			if now, ok := retiredFields[n.Sel.Name]; ok {
				if _, called := retiredMethods[n.Sel.Name]; !called || !isCallee(f, n) {
					add(n, "the field "+n.Sel.Name, now)
				}
			}
		case *ast.CallExpr:
			if s, ok := n.Fun.(*ast.SelectorExpr); ok {
				if now, ok := retiredMethods[s.Sel.Name]; ok {
					add(s, "the method "+s.Sel.Name, now)
				}
			}
		case *ast.CompositeLit:
			if s, ok := n.Type.(*ast.SelectorExpr); ok {
				if x, ok := s.X.(*ast.Ident); ok && names[x.Name] != "" {
					for _, e := range n.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok {
							if k, ok := kv.Key.(*ast.Ident); ok {
								if now, ok := retiredFields[k.Name]; ok {
									add(k, "the key "+k.Name, now)
								}
							}
						}
					}
				}
			}
		}
		return true
	})
	return dedupe(out), nil
}

// isCallee reports whether sel is the function of a call, which the call
// case reports with the method's name.
func isCallee(f *ast.File, sel *ast.SelectorExpr) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && c.Fun == ast.Expr(sel) {
			found = true
		}
		return !found
	})
	return found
}

// dedupe drops a finding repeated at one position.
func dedupe(in []finding) []finding {
	seen := map[string]bool{}
	var out []finding
	for _, f := range in {
		if k := f.pos + f.msg; !seen[k] {
			seen[k] = true
			out = append(out, f)
		}
	}
	return out
}
