package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// --- an owner from the request, through Unrestricted ------------------------

// requestCalls are the methods of *http.Request, and of the values it
// holds, whose result came from the person who sent the request.
var requestCalls = map[string]bool{"FormValue": true, "PostFormValue": true, "PathValue": true, "FormFile": true, "Cookie": true, "Query": true, "MultipartReader": true}

// requestFields are the fields of *http.Request that hold what its sender
// wrote.
var requestFields = map[string]bool{"Form": true, "PostForm": true, "MultipartForm": true, "Header": true, "URL": true, "Body": true}

// fromRequest reports whether the expression reads anything the request's
// sender chose, directly or through a variable in tainted.
func fromRequest(e ast.Node, tainted map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && requestCalls[sel.Sel.Name] {
				found = true
			}
		case *ast.SelectorExpr:
			if requestFields[x.Sel.Name] {
				found = true
			}
		case *ast.Ident:
			if tainted[x.Name] {
				found = true
			}
		}
		return !found
	})
	return found
}

// taint lists the variables in fn that hold a value from the request: those
// assigned from it, and those a call that reads it fills through a pointer,
// such as json.NewDecoder(r.Body).Decode(&in).
func taint(fn *ast.FuncDecl) map[string]bool {
	tainted := map[string]bool{}
	mark := func(e ast.Expr) bool {
		if id, ok := e.(*ast.Ident); ok && id.Name != "_" && !tainted[id.Name] {
			tainted[id.Name] = true
			return true
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, rhs := range x.Rhs {
					if fromRequest(rhs, tainted) {
						for _, lhs := range x.Lhs {
							changed = mark(lhs) || changed
						}
						break
					}
				}
			case *ast.ValueSpec:
				for _, v := range x.Values {
					if fromRequest(v, tainted) {
						for _, name := range x.Names {
							changed = mark(name) || changed
						}
						break
					}
				}
			case *ast.CallExpr:
				if fromRequest(x, tainted) {
					for _, a := range x.Args {
						if u, ok := a.(*ast.UnaryExpr); ok && u.Op == token.AND {
							changed = mark(u.X) || changed
						}
					}
				}
			}
			return true
		})
	}
	return tainted
}

// checkOwnerFromRequest warns when an Unrestricted value's CreateFor or
// CreateUnderFor is given an owner taken from the request. CreateFor is for
// an owner the gateway named, such as in a webhook or a scheduled job; a
// record one person adds in another's name belongs under create:
// on_behalf:<role>, where the role is checked, the person who added it is
// recorded, and testkit and kitmutate can see both.
func checkOwnerFromRequest(root string, _ *manifest.Manifest) []finding {
	type file struct {
		f   *ast.File
		rel string
	}
	fset := token.NewFileSet()
	byDir := map[string][]file{}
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
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil || f.Name.Name == "ownership" {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		byDir[filepath.Dir(path)] = append(byDir[filepath.Dir(path)], file{f, filepath.ToSlash(rel)})
		return nil
	})
	var out []finding
	for _, files := range byDir {
		// The package-level variables that hold an Unrestricted value.
		everyone := map[string]bool{}
		for _, fl := range files {
			local := ownershipName(fl.f)
			for _, decl := range fl.f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, v := range vs.Values {
						if isUnrestricted(v, local) && i < len(vs.Names) {
							everyone[vs.Names[i].Name] = true
						}
					}
				}
			}
		}
		for _, fl := range files {
			local := ownershipName(fl.f)
			for _, decl := range fl.f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				tainted := taint(fn)
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || (sel.Sel.Name != "CreateFor" && sel.Sel.Name != "CreateUnderFor") {
						return true
					}
					id, isIdent := sel.X.(*ast.Ident)
					if !(isIdent && everyone[id.Name]) && !isUnrestricted(sel.X, local) {
						return true
					}
					for _, a := range call.Args {
						if fromRequest(a, tainted) {
							pos := fset.Position(call.Pos())
							pos.Filename = fl.rel
							out = append(out, finding{pos.String(), "ownership", fmt.Sprintf(
								"%s is given a value from the request, so anyone who can send this request can add a record in another person's name, and neither the role that may do so nor the person who did is recorded. To add a record for someone else, declare create: on_behalf:<role> and recorded_by on the table in app.yaml and take the grant from CreateOnBehalf (the kit's README, \"Records added for someone else\")",
								sel.Sel.Name)})
							break
						}
					}
					return true
				})
			}
		}
	}
	return out
}

// ownershipName is the name the file gives the ownership package, or "".
func ownershipName(f *ast.File) string {
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == ownershipPkg {
			if imp.Name != nil {
				return imp.Name.Name
			}
			return "ownership"
		}
	}
	return ""
}

// isUnrestricted reports whether e is a call to the ownership package's
// Unrestricted.
func isUnrestricted(e ast.Expr, local string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || local == "" {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Unrestricted" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == local
}
