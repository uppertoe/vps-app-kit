package main

import (
	"fmt"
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

// The team checks fail an app that declares tenancy when its code can
// reach a tenanted table without the team handle (ownership.Policy's
// Team). They are findings, not warnings: the handle is what keeps one
// team's rows from another's, and a path around it is not a design
// decision for the author to make.
//
// kitlint has no type information, so the checks go by names, and that makes
// them a backstop and not a proof: the handle is the guarantee, and these
// rules refuse the ordinary ways to go around it, including the aliased and
// indirect ones. A determined author can still write code they do not
// catch, which is why the handle is the only way the kit offers, why
// ownership.New refuses to start over a table it was not told about, and why
// a reviewer reads app.yaml's tenancy.global list. This is an application
// safeguard, not row-level security.

// rawDataMethods are database/sql's methods that run SQL. The team
// handle's methods have other names (Rows, Row, Insert, Update, Delete,
// InTx), so none of these has a legitimate use in such an app.
var rawDataMethods = map[string]bool{
	"Query": true, "QueryContext": true, "QueryRow": true, "QueryRowContext": true,
	"Exec": true, "ExecContext": true, "Prepare": true, "PrepareContext": true,
	"Begin": true, "BeginTx": true, "Conn": true,
}

// rawSQLTypes are database/sql's types that hold a connection or run SQL,
// and its constructors.
var rawSQLTypes = map[string]bool{"DB": true, "Tx": true, "Conn": true, "Stmt": true, "Open": true, "OpenDB": true}

// callerTenantMethods take a tenant as an argument, so a handler could pass
// one from a form. The team handle takes it from the verified context.
var callerTenantMethods = map[string]bool{"ScopeIn": true, "GrantIn": true, "CreateForTenant": true, "CreateUnderForTenant": true}

// bannedImports reach a database, or the language's escape hatches, outside
// the handle.
var bannedImports = []string{
	"database/sql/driver", "modernc.org/sqlite", "github.com/mattn/go-sqlite3", "github.com/glebarez/",
	"zombiezen.com/go/sqlite", "crawshaw.io/sqlite", "github.com/jmoiron/sqlx", "gorm.io/", "github.com/uptrace/bun",
	"entgo.io/", "github.com/go-gorm/", "github.com/doug-martin/goqu", "reflect", "unsafe",
}

const (
	teamHint = "an app that declares tenancy reaches its tables through ownership.Policy.Team (or Global for a table listed under tenancy.global in app.yaml)"
)

// checkTeam returns the findings for an app that declares tenancy, and
// none for any other.
func checkTeam(root string, m *manifest.Manifest) ([]finding, error) {
	if !m.Tenanted() {
		return nil, nil
	}
	var out []finding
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
		fs, err := lintTeamSource(rel, src)
		if err != nil {
			return err
		}
		out = append(out, fs...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return append(out, checkTeamMigrations(root, m)...), nil
}

// lintTeamSource applies the Go rules to one file.
func lintTeamSource(rel string, src []byte) ([]finding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []finding
	add := func(n ast.Node, msg string) {
		pos := fset.Position(n.Pos())
		pos.Filename = rel
		out = append(out, finding{pos.String(), "team", msg})
	}
	// pkgs maps each import's local name to its path, so an aliased import
	// is still recognised.
	pkgs := map[string]string{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name == "." && p == "database/sql" {
			add(imp, "a dot import of database/sql hides which names reach the database; import it by name, and "+teamHint)
		}
		for _, b := range bannedImports {
			if p == b || (strings.HasSuffix(b, "/") && strings.HasPrefix(p, b)) {
				add(imp, p+" reaches the database, or the language's escape hatches, outside the team handle; "+teamHint)
			}
		}
		pkgs[name] = p
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if p, isPkg := pkgs[id.Name]; isPkg {
					switch {
					case p == "database/sql" && rawSQLTypes[x.Sel.Name]:
						add(x, "sql."+x.Sel.Name+" holds or opens a raw database handle; "+teamHint)
					case p == "github.com/uppertoe/vps-app-kit/gateway" && x.Sel.Name == "WithIdentity":
						add(x, "gateway.WithIdentity builds an identity the caller chooses; the router attaches the verified one, and "+teamHint)
					}
					return true
				}
			}
			name := x.Sel.Name
			switch {
			case rawDataMethods[name]:
				add(x, fmt.Sprintf("%s runs SQL on a raw handle, and a method value or an interface that names it is the same path; %s", name, teamHint))
			case callerTenantMethods[name]:
				add(x, name+" takes a tenant as an argument, which a handler could take from a request; get the team from Policy.Team, which reads the verified one")
			}
		case *ast.InterfaceType:
			for _, m := range x.Methods.List {
				for _, nm := range m.Names {
					if rawDataMethods[nm.Name] {
						add(nm, "an interface that declares "+nm.Name+" lets a raw database handle in; "+teamHint)
					}
				}
			}
		}
		return true
	})
	// A zero-argument Query() or Exec() is not database/sql's (the standard
	// library's URL.Query is one); drop those.
	return keepRealSQLCalls(f, fset, rel, out), nil
}

// keepRealSQLCalls removes the findings for Query and Exec called with no
// argument, which database/sql's methods never are.
func keepRealSQLCalls(f *ast.File, fset *token.FileSet, rel string, in []finding) []finding {
	zero := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && len(c.Args) == 0 {
			if s, ok := c.Fun.(*ast.SelectorExpr); ok && (s.Sel.Name == "Query" || s.Sel.Name == "Exec") {
				pos := fset.Position(s.Pos())
				pos.Filename = rel
				zero[pos.String()] = true
			}
		}
		return true
	})
	var out []finding
	for _, x := range in {
		if !zero[x.pos] {
			out = append(out, x)
		}
	}
	return out
}

var (
	createViewRe = regexp.MustCompile("(?is)create\\s+(?:temp\\w*\\s+)?(?:virtual\\s+)?(table|view)\\s+(?:if\\s+not\\s+exists\\s+)?[\"`\\[]?([a-z_][a-z0-9_]*)")
)

// checkTeamMigrations finds a migration that creates a table the manifest
// does not declare, under records or under tenancy.global, and a view over a
// declared table. The kit's own tables (kit_, sched_) are exempt.
func checkTeamMigrations(root string, m *manifest.Manifest) []finding {
	declared := map[string]bool{}
	for _, r := range m.Records {
		declared[r.Table] = true
	}
	global := map[string]bool{}
	for _, g := range m.Tenancy.Global {
		global[g.Table] = true
	}
	files, _ := filepath.Glob(filepath.Join(root, "internal", "store", "migrations", "*.sql"))
	var out []finding
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(root, p)
		src := commentRe.ReplaceAllStringFunc(string(b), func(c string) string { return strings.Repeat(" ", len(c)) })
		lineAt := func(i int) int { return strings.Count(src[:i], "\n") + 1 }
		for _, mm := range createViewRe.FindAllStringSubmatchIndex(src, -1) {
			kind, name := strings.ToLower(src[mm[2]:mm[3]]), strings.ToLower(src[mm[4]:mm[5]])
			where := fmt.Sprintf("%s:%d", rel, lineAt(mm[0]))
			if strings.HasPrefix(name, "kit_") || strings.HasPrefix(name, "sched_") || strings.HasPrefix(name, "sqlite_") {
				continue
			}
			if kind == "view" {
				// A view's body is not scoped by the team handle.
				end := len(src)
				if i := strings.Index(src[mm[1]:], ";"); i >= 0 {
					end = mm[1] + i
				}
				for _, w := range regexp.MustCompile(`[a-z_][a-z0-9_]*`).FindAllString(strings.ToLower(src[mm[1]:end]), -1) {
					if declared[w] {
						out = append(out, finding{where, "team", fmt.Sprintf("the view %s reads %s, a table kept apart for each team; a view's body is not scoped by the team handle, so read the table through the handle instead", name, w)})
						break
					}
				}
				continue
			}
			if !declared[name] && !global[name] {
				out = append(out, finding{where, "team", fmt.Sprintf("the migration creates %s, which app.yaml declares neither under records, with its tenant column, nor under tenancy.global, with its reason", name)})
			}
		}
	}
	return out
}
