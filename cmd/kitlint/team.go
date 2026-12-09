package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// The team checks fail an app that declares tenancy when its code could
// build or borrow a team the router did not verify. They are findings, not
// warnings: the team an identity names decides whose records a request
// reaches, and a way to choose it is not a design decision for the author.
//
// kitlint has no type information, so the checks go by names and imports,
// and that makes them a backstop and not a proof: the kit's own code takes
// a team only from a value an app cannot build (internal/verified).

// bannedStd are standard-library packages that defeat the protection of an
// unexported value, which is how the verified team is kept from an app.
//
// C is the cgo pseudo-package: C code can read any memory of the program,
// the unexported key included, and no list of Go packages describes it.
var bannedStd = map[string]bool{"reflect": true, "unsafe": true, "C": true}

// allowedThirdParty are the only imports from outside the standard library,
// the kit and the app's own module that an app declaring tenancy may make.
// Any other package could reach the database or a context value outside the
// kit's own code, so it is refused until the kit's list names it; the list
// is reviewed with the kit.
var allowedThirdParty = []string{
	"github.com/uppertoe/vps-app-kit/", "github.com/uppertoe/vps-site-brands", "gopkg.in/yaml.v3", "golang.org/x/",
}

const (
	testkitPkg = "github.com/uppertoe/vps-app-kit/testkit"
	teamHint   = "the router attaches the verified team, and an app takes it from there"
)

// checkTeam returns the findings for an app that declares tenancy, and none
// for any other.
func checkTeam(root string, m *manifest.Manifest) ([]finding, error) {
	if !m.Tenanted() {
		return nil, nil
	}
	var out []finding
	module := moduleOf(root)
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
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		fs, err := lintTeamSource(rel, src, module)
		if err != nil {
			return err
		}
		out = append(out, fs...)
		return nil
	})
	return out, err
}

// lintTeamSource applies the rules to one file of the app, whose module is
// module.
func lintTeamSource(rel string, src []byte, module string) ([]finding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []finding
	add := func(n ast.Node, msg string) {
		pos := fset.Position(n.Pos())
		pos.Filename = rel
		out = append(out, finding{pos.String(), "team", msg})
	}
	pkgs := map[string]string{} // local name to path, so an alias is still recognised
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		pkgs[name] = p
		if name == "." && (p == gatewayPkg || p == ownershipPkg) {
			add(imp, "a dot import of "+p+" hides which of its names build an identity; import it by name")
		}
		if p == testkitPkg || strings.HasPrefix(p, testkitPkg+"/") {
			add(imp, "testkit builds contexts for an app's tests and may not be imported by code that ships; import it from a _test.go file")
		}
		switch {
		case p == "C":
			add(imp, "cgo (import \"C\") can read any memory of the program, the verified team included; an app has no use for it")
		case bannedStd[p]:
			add(imp, p+" defeats the protection of the verified team; an app has no use for it here")
		case !strings.Contains(strings.SplitN(p, "/", 2)[0], "."):
			// the standard library
		case module != "" && (p == module || strings.HasPrefix(p, module+"/")):
			// the app's own packages
		default:
			ok := false
			for _, a := range allowedThirdParty {
				if p == a || (strings.HasSuffix(a, "/") && strings.HasPrefix(p, a)) || strings.HasPrefix(p, a+"/") {
					ok = true
				}
			}
			if !ok {
				add(imp, p+" is not on the list of third-party packages an app declaring tenancy may import; ask for it to be added to the kit's list")
			}
		}
	}
	// A go:linkname directive names another package's unexported symbol, the
	// verified-team marker included, and needs neither unsafe nor reflect.
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "//go:linkname") {
				add(c, "a go:linkname directive reaches another package's unexported names; "+teamHint)
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		x, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := x.X.(*ast.Ident); ok && pkgs[id.Name] == gatewayPkg && x.Sel.Name == "WithIdentity" {
			add(x, "gateway.WithIdentity builds an identity the caller chooses; "+teamHint)
		}
		return true
	})
	return out, nil
}
