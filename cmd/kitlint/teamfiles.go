package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// The checks for an app whose teams keep their records in files
// (teams.storage: files). Each is a finding, since each is a way past the
// file that a team's handle is:
//
//   - table-creating SQL outside the migrations, because a table made at run
//     time is in no migration, so no team file or the app database is checked
//     against it;
//   - ATTACH, DETACH, VACUUM INTO and load_extension in any SQL, which reach a
//     second file through the first;
//   - sql.Open and sqlitex.OpenWith, and a second sqlitex.Open, which open a
//     database file the kit does not hand out;
//   - a GET handler that writes, because the router binds writes to the team
//     and a GET is not bound.
//
// kitlint has no type information, so the checks go by names and string
// literals and are a backstop for a mistake, not a proof; a hostile author is
// contained by the server.

var (
	reDDL    = regexp.MustCompile(`(?i)\b(create|alter|drop)\s+(temp\s+|temporary\s+|unique\s+|virtual\s+)*(table|index|view|trigger)\b`)
	reAttach = regexp.MustCompile(`(?i)\b(attach|detach)\b|\bvacuum\b[^;]*\binto\b|\bload_extension\b`)
	reWrite  = regexp.MustCompile(`(?i)^\s*(insert|update|delete|replace)\b|\b(insert\s+into|delete\s+from|replace\s+into)\b|\bupdate\s+["\x60\[]?\w+["\x60\]]?\s+set\b`)
	writeFns = map[string]bool{"Exec": true, "ExecContext": true, "Tx": true, "Begin": true, "BeginTx": true}
)

func checkTeamFiles(root string, m *manifest.Manifest) ([]finding, error) {
	if !m.TeamFiles() {
		return nil, nil
	}
	var out []finding
	type file struct {
		rel string
		f   *ast.File
		fs  *token.FileSet
	}
	var files []file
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
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files = append(files, file{rel, f, fset})
		return nil
	})
	if err != nil {
		return nil, err
	}
	add := func(fset *token.FileSet, rel string, n ast.Node, rule, msg string) {
		pos := fset.Position(n.Pos())
		pos.Filename = rel
		out = append(out, finding{pos.String(), rule, msg})
	}
	decls := map[string][]*ast.FuncDecl{}
	for _, fl := range files {
		for _, d := range fl.f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls[fd.Name.Name] = append(decls[fd.Name.Name], fd)
			}
		}
	}
	opens := 0
	for _, fl := range files {
		covered := map[*ast.BasicLit]bool{}
		check := func(n ast.Node, s string) {
			switch {
			case reAttach.MatchString(s):
				add(fl.fs, fl.rel, n, "teamfiles", "ATTACH, DETACH, VACUUM INTO and load_extension reach a second database file through the first; a team's records are reached only through its own handle")
			case reDDL.MatchString(s):
				add(fl.fs, fl.rel, n, "teamfiles", "SQL that creates, alters or drops a table, index, view or trigger belongs in a migration (migrations/ for the app's database, migrations/team for each team's file), where it is numbered and checked")
			}
		}
		ast.Inspect(fl.f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				if x.Op == token.ADD {
					var lits []*ast.BasicLit
					if s, ok := foldStrings(x, &lits); ok {
						for _, l := range lits {
							covered[l] = true
						}
						check(x, s)
						return false
					}
				}
			case *ast.BasicLit:
				if x.Kind == token.STRING && !covered[x] {
					if s, err := strconv.Unquote(x.Value); err == nil {
						check(x, s)
					}
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok {
						switch id.Name + "." + sel.Sel.Name {
						case "sql.Open", "sqlitex.OpenWith":
							add(fl.fs, fl.rel, x, "teamfiles", id.Name+"."+sel.Sel.Name+" opens a database file the kit does not hand out; the app's database is opened once with sqlitex.Open, and a team's records are reached through teamstore")
						case "sqlitex.Open":
							if opens++; opens > 1 {
								add(fl.fs, fl.rel, x, "teamfiles", "sqlitex.Open is called more than once; the app opens its one database a single time, and a team's records are reached through teamstore")
							}
						}
					}
				}
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") && len(x.Args) >= 2 {
					lit, ok := x.Args[0].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return true
					}
					pat, _ := strconv.Unquote(lit.Value)
					if !strings.HasPrefix(pat, "GET ") && !strings.HasPrefix(pat, "HEAD ") {
						return true
					}
					if where := writesIn(x.Args[len(x.Args)-1], decls, map[*ast.FuncDecl]bool{}, 4); where != "" {
						add(fl.fs, fl.rel, x, "get-writes", "the GET handler for "+strconv.Quote(pat)+" writes ("+where+"); the router binds only writes to the team, and a GET is not bound, so a write belongs in a POST, PUT, PATCH or DELETE handler")
					}
				}
			}
			return true
		})
	}
	return out, nil
}

// writesIn reports, as a short description, the first database write that the
// handler expression reaches: in a function literal, or in a function or
// method of the app that the handler names, followed to the given depth by the
// names of the functions it calls. It returns "" when it finds none.
func writesIn(e ast.Expr, decls map[string][]*ast.FuncDecl, seen map[*ast.FuncDecl]bool, depth int) string {
	var body ast.Node
	switch x := e.(type) {
	case *ast.FuncLit:
		body = x.Body
	case *ast.Ident:
		return writesInNamed(x.Name, decls, seen, depth)
	case *ast.SelectorExpr:
		return writesInNamed(x.Sel.Name, decls, seen, depth)
	case *ast.CallExpr:
		// access.Role(...)(handler) style wrappers: look at every argument.
		for _, a := range x.Args {
			if w := writesIn(a, decls, seen, depth); w != "" {
				return w
			}
		}
		return ""
	default:
		return ""
	}
	return writesInBody(body, decls, seen, depth)
}

func writesInNamed(name string, decls map[string][]*ast.FuncDecl, seen map[*ast.FuncDecl]bool, depth int) string {
	if depth <= 0 {
		return ""
	}
	for _, fd := range decls[name] {
		if seen[fd] {
			continue
		}
		seen[fd] = true
		if w := writesInBody(fd.Body, decls, seen, depth-1); w != "" {
			return name + " " + w
		}
	}
	return ""
}

func writesInBody(body ast.Node, decls map[string][]*ast.FuncDecl, seen map[*ast.FuncDecl]bool, depth int) string {
	found := ""
	ast.Inspect(body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if s, err := strconv.Unquote(x.Value); err == nil && reWrite.MatchString(s) {
					found = "it runs " + strings.ToUpper(strings.Fields(strings.TrimLeft(s, " \t\n"))[0]) + " SQL"
				}
			}
		case *ast.CallExpr:
			name := ""
			switch f := x.Fun.(type) {
			case *ast.SelectorExpr:
				name = f.Sel.Name
			case *ast.Ident:
				name = f.Name
			}
			if writeFns[name] {
				found = "it calls " + name
				return false
			}
			if w := writesInNamed(name, decls, seen, depth); w != "" {
				found = "through " + w
			}
		}
		return true
	})
	return found
}
