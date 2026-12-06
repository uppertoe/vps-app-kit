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

// unit is one function the taint is followed through: a declared
// function, or a function literal held by a package-level variable.
type unit struct {
	// name is the declared function's name, "" for a literal, and params
	// its parameters in order, for following a value into a helper.
	name   string
	params []string
	// gateway is the name the file gives the kit's gateway package, or "".
	gateway string
	body    *ast.BlockStmt
	// reqs names the function's *http.Request parameters, and those of the
	// function literals inside it.
	reqs map[string]bool
}

// isRequestType reports whether e is *http.Request.
func isRequestType(e ast.Expr) bool {
	st, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := st.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Request" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "http"
}

// newUnit gathers the *http.Request parameters of ft and of every function
// literal in body.
func newUnit(name string, ft *ast.FuncType, body *ast.BlockStmt, gw string) unit {
	u := unit{name: name, gateway: gw, body: body, reqs: map[string]bool{}}
	if ft.Params != nil {
		for _, f := range ft.Params.List {
			if len(f.Names) == 0 {
				u.params = append(u.params, "_")
			}
			for _, n := range f.Names {
				u.params = append(u.params, n.Name)
			}
		}
	}
	add := func(ft *ast.FuncType) {
		if ft == nil || ft.Params == nil {
			return
		}
		for _, f := range ft.Params.List {
			if isRequestType(f.Type) {
				for _, n := range f.Names {
					u.reqs[n.Name] = true
				}
			}
		}
	}
	add(ft)
	ast.Inspect(body, func(n ast.Node) bool {
		if fl, ok := n.(*ast.FuncLit); ok {
			add(fl.Type)
		}
		return true
	})
	return u
}

// fromRequest reports whether the expression reads anything the request's
// sender chose: a request method or field, a variable in tainted, or a call
// that is handed the request itself, such as emailFrom(r). A call into the
// kit's gateway package, matched by its import path, reads the gateway's
// identity, not the sender's words, and is left out.
func (u unit) fromRequest(e ast.Node, tainted map[string]bool) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && u.gateway != "" && id.Name == u.gateway {
					return false
				}
				if requestCalls[sel.Sel.Name] {
					found = true
				}
			}
			for _, a := range x.Args {
				if id, ok := a.(*ast.Ident); ok && u.reqs[id.Name] {
					found = true
				}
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

// root is the variable at the base of an expression such as in.Email,
// in.Items[0] or *p, or nil.
func root(e ast.Expr) *ast.Ident {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		default:
			return nil
		}
	}
}

// taint lists the variables in the unit that hold a value from the request:
// those assigned from it, whole or in part (in.Email = r.FormValue(...)
// taints in), those a range over it yields, and those a call that reads it
// fills through a pointer, such as json.NewDecoder(r.Body).Decode(&in).
func (u unit) taint(seed map[string]bool) map[string]bool {
	tainted := map[string]bool{}
	for k := range seed {
		tainted[k] = true
	}
	mark := func(e ast.Expr) bool {
		if id := root(e); id != nil && id.Name != "_" && !tainted[id.Name] {
			tainted[id.Name] = true
			return true
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		ast.Inspect(u.body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for _, rhs := range x.Rhs {
					if u.fromRequest(rhs, tainted) {
						for _, lhs := range x.Lhs {
							changed = mark(lhs) || changed
						}
						break
					}
				}
			case *ast.ValueSpec:
				for _, v := range x.Values {
					if u.fromRequest(v, tainted) {
						for _, name := range x.Names {
							changed = mark(name) || changed
						}
						break
					}
				}
			case *ast.RangeStmt:
				if u.fromRequest(x.X, tainted) {
					if x.Key != nil {
						changed = mark(x.Key) || changed
					}
					if x.Value != nil {
						changed = mark(x.Value) || changed
					}
				}
			case *ast.CallExpr:
				if u.fromRequest(x, tainted) {
					for _, a := range x.Args {
						if ue, ok := a.(*ast.UnaryExpr); ok && ue.Op == token.AND {
							changed = mark(ue.X) || changed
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
		// Every function of the package, and every handler held by a
		// package-level variable.
		type place struct {
			u   unit
			rel string
		}
		var places []place
		for _, fl := range files {
			gw := importName(fl.f, gatewayPkg)
			for _, decl := range fl.f.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Body != nil {
						places = append(places, place{newUnit(d.Name.Name, d.Type, d.Body, gw), fl.rel})
					}
				case *ast.GenDecl:
					if d.Tok != token.VAR {
						continue
					}
					for _, spec := range d.Specs {
						for _, v := range spec.(*ast.ValueSpec).Values {
							if lit, ok := v.(*ast.FuncLit); ok {
								places = append(places, place{newUnit("", lit.Type, lit.Body, gw), fl.rel})
							}
						}
					}
				}
			}
		}
		// A value from the request handed to a helper of the same package,
		// such as lendTo(email), taints the helper's parameter. Helpers are
		// matched by name, a method by its name alone, until nothing more
		// is tainted.
		seeds := make([]map[string]bool, len(places))
		for i := range seeds {
			seeds[i] = map[string]bool{}
		}
		taints := make([]map[string]bool, len(places))
		for changed := true; changed; {
			changed = false
			for i, pl := range places {
				taints[i] = pl.u.taint(seeds[i])
				ast.Inspect(pl.u.body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					var name string
					switch f := call.Fun.(type) {
					case *ast.Ident:
						name = f.Name
					case *ast.SelectorExpr:
						name = f.Sel.Name
					}
					if name == "" {
						return true
					}
					for j, a := range call.Args {
						if !pl.u.fromRequest(a, taints[i]) {
							continue
						}
						for k, other := range places {
							if other.u.name == name && j < len(other.u.params) && other.u.params[j] != "_" && !seeds[k][other.u.params[j]] {
								seeds[k][other.u.params[j]] = true
								changed = true
							}
						}
					}
					return true
				})
			}
		}
		// CreateFor and CreateUnderFor are matched by name on any receiver,
		// so a value held in a local, a field or anything else is covered,
		// and so is a change to the receiver's type.
		for i, pl := range places {
			ast.Inspect(pl.u.body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "CreateFor" && sel.Sel.Name != "CreateUnderFor") {
					return true
				}
				for _, a := range call.Args {
					if pl.u.fromRequest(a, taints[i]) {
						pos := fset.Position(call.Pos())
						pos.Filename = pl.rel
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
	return out
}

const gatewayPkg = "github.com/uppertoe/vps-app-kit/gateway"

// importName is the name the file gives the package at path, or "".
func importName(f *ast.File, path string) string {
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == path {
			if imp.Name != nil {
				return imp.Name.Name
			}
			return path[strings.LastIndexByte(path, '/')+1:]
		}
	}
	return ""
}
