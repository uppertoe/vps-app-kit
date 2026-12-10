package teamsetting_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"testing"
)

// These are the public names promised for removal in v0.30.0. Checking the
// declarations also catches an unused alias that consumer compilation would miss.
func TestPromisedSourceAliasesAreAbsent(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "../..")
	removed := map[string][]string{
		"gateway":   {"EnvSendsTenant", "ErrBadTenant", "ErrNoTenantKey", "TenantRe", "ValidTenant", "RequireTenancy", "TenancyRequired", "TenantKey", "Tenant"},
		"ownership": {"SettingTenant", "ErrNoTenant", "ErrNotTenanted", "Tenanted", "Tenant", "CreateForTenant", "CreateUnderForTenant"},
		"jobs":      {"CancelTenant", "ExpireTenant", "Tenant"},
		"mail":      {"HeaderTenant"}, "manifest": {"Tenancy", "Tenanted", "Tenant"},
		"seed": {"Tenant", "Tenants"}, "testkit": {"Tenant", "TenantA", "TenantB"},
		"teams": {"EnvTokenTenant", "PathUsageTenant", "PathExpireTenant"},
	}
	for pkg, names := range removed {
		paths, err := filepath.Glob(filepath.Join(root, pkg, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if matched, _ := filepath.Match("*_test.go", filepath.Base(path)); matched {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			check := func(name string) {
				for _, old := range names {
					if name == old {
						t.Errorf("%s still declares removed name %s", path, old)
					}
				}
			}
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					check(d.Name.Name)
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch spec := spec.(type) {
						case *ast.ValueSpec:
							for _, n := range spec.Names {
								check(n.Name)
							}
						case *ast.TypeSpec:
							check(spec.Name.Name)
							if st, ok := spec.Type.(*ast.StructType); ok && ast.IsExported(spec.Name.Name) {
								for _, field := range st.Fields.List {
									for _, n := range field.Names {
										check(n.Name)
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if files, _ := filepath.Glob(filepath.Join(root, "tenancy", "*.go")); len(files) != 0 {
		t.Fatal("removed tenancy package still exists")
	}
}
