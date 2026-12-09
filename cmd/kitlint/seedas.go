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

const seedPkg = "github.com/uppertoe/vps-app-kit/seed"

// checkSeedAs refuses a call to seed.As, which makes a context act as a
// verified team for an offline seeding command, anywhere but under cmd/seed or in
// a _test.go file. The function exists only when the tag kitseed or kittest is
// set, so a build that ships fails to compile if it is referred to; this
// finds the reference earlier, in the file that makes it.
func checkSeedAs(root string, _ *manifest.Manifest) []finding {
	var out []finding
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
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
		rel, _ := filepath.Rel(root, path)
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			strings.HasPrefix(rel, filepath.Join("cmd", "seed")+string(filepath.Separator)) {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		names := map[string]bool{}
		for _, im := range f.Imports {
			if p, _ := strconv.Unquote(im.Path.Value); p == seedPkg {
				name := "seed"
				if im.Name != nil {
					name = im.Name.Name
				}
				if name == "." {
					pos := fset.Position(im.Pos())
					out = append(out, finding{pos.String(), "seed-as", "a dot import of the seed package hides references to seed.As; import it by name"})
					continue
				}
				names[name] = true
			}
		}
		if len(names) == 0 {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "As" {
				if id, ok := sel.X.(*ast.Ident); ok && names[id.Name] {
					pos := fset.Position(sel.Pos())
					pos.Filename = rel
					out = append(out, finding{pos.String(), "seed-as", "seed.As makes a context act as a verified team, for an offline seeding command; it may be called only under cmd/seed or in a _test.go file, never in the code the server runs"})
				}
			}
			return true
		})
		return nil
	})
	return out
}
