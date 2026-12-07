package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/testkit"
)

// The ownership checks are warnings, never failures: which records a person
// may reach is the author's decision, and the kit enforces nothing at this
// layer that the author has not declared. They point at the places where a
// declared table is reached without the ownership package's proof, and at
// tables that look as though they hold people's records but are not
// declared.

const ownershipPkg = "github.com/uppertoe/vps-app-kit/ownership"

// checkOwnership returns the ownership warnings for an app repository.
func checkOwnership(root string, m *manifest.Manifest) []finding {
	var out []finding
	if len(m.Records) > 0 {
		_, inDocs := os.Stat(filepath.Join(root, "design-docs", "access-matrix.md"))
		_, atRoot := os.Stat(filepath.Join(root, "access-matrix.md"))
		if inDocs != nil && atRoot != nil {
			out = append(out, finding{"design-docs/access-matrix.md", "ownership",
				"app.yaml declares records, but there is no access matrix saying who may read and change them; write design-docs/access-matrix.md with the author, and test it with the kit's testkit package"})
		}
		out = append(out, checkRecordsPage(root)...)
	}
	out = append(out, checkOwnershipCode(root, m)...)
	out = append(out, checkOwnerColumns(root, m)...)
	return out
}

// checkWorkspaceMatrix fails a Network or Break-glass card cell other than
// no in the access matrix of an app with workspaces, which admits only
// signed-in members of a workspace: the app refuses such routes at start,
// so the matrix must not promise them. Unlike the ownership warnings, this
// is a failure, because no choice of the author's can make it right.
func checkWorkspaceMatrix(root string, m *manifest.Manifest) []finding {
	if !m.Tenanted() {
		return nil
	}
	rel := filepath.Join("design-docs", "access-matrix.md")
	src, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		rel = "access-matrix.md"
		if src, err = os.ReadFile(filepath.Join(root, rel)); err != nil {
			return nil
		}
	}
	mx, perr := testkit.ParseMatrix(string(src))
	var out []finding
	if perr != nil {
		for _, line := range strings.Split(perr.Error(), "\n") {
			if strings.Contains(line, "members of a workspace") {
				out = append(out, finding{rel, "workspaces", line})
			}
		}
	}
	if mx == nil {
		return out
	}
	for _, row := range mx.Rows {
		for _, key := range []string{testkit.Network, testkit.Card} {
			if c, ok := row.Cells[key]; ok && c != testkit.No {
				out = append(out, finding{fmt.Sprintf("%s:%d", rel, row.Line), "workspaces",
					fmt.Sprintf("`%s` allows a %s, but app.yaml declares workspaces, and an app with workspaces admits only signed-in members of a workspace; a network or a break-glass card belongs to none, so the cell must read no", row.ID, key)})
			}
		}
	}
	return out
}

// checkRecordsPage compares design-docs/records.md with a fresh generation.
func checkRecordsPage(root string) []finding {
	rel := filepath.Join("design-docs", "records.md")
	cmd := exec.Command("go", "run", "./cmd/server", "-records")
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	fresh, err := cmd.Output()
	if err != nil {
		return []finding{{rel, "ownership", "could not generate the records page with go run ./cmd/server -records: " + strings.TrimSpace(stderr.String())}}
	}
	cur, _ := os.ReadFile(filepath.Join(root, rel))
	if !bytes.Equal(fresh, cur) {
		return []finding{{rel, "ownership", "differs from a fresh generation; run make generate and commit the result"}}
	}
	return nil
}

var (
	sqlVerbRe   = regexp.MustCompile(`(?i)\b(select|insert|update|delete|replace)\b`)
	writeVerbRe = regexp.MustCompile(`(?i)\b(insert|update|delete|replace|upsert|create|drop|alter)\b`)
	// changeRe finds a statement that changes existing rows, which a
	// function holding only a Scope must not build.
	changeRe = regexp.MustCompile(`(?i)\b(update\s+["\x60\[]?[a-z_][a-z0-9_]*["\x60\]]?\s+set|delete\s+from)\b`)
)

// readableByAll lists the declared tables whose every record everyone who
// may open the page may read: read: public, and a child table that leaves
// reading to such a parent or declares read: public itself.
func readableByAll(m *manifest.Manifest) map[string]bool {
	out := map[string]bool{}
	var open func(r manifest.Record, depth int) bool
	open = func(r manifest.Record, depth int) bool {
		if depth > len(m.Records) {
			return false // a loop, which manifest.Parse refuses
		}
		if !r.Inherited(r.Read) && strings.TrimSpace(r.Read) != manifest.ModePublic {
			return false
		}
		if !r.IsChild() {
			return true
		}
		p, ok := m.RecordFor(r.ChildOf)
		return ok && open(p, depth+1)
	}
	for _, r := range m.Records {
		if open(r, 0) {
			out[r.Table] = true
		}
	}
	return out
}

// tableRefRe matches SQL that reads or writes the table.
func tableRefRe(table string) *regexp.Regexp {
	return regexp.MustCompile("(?i)\\b(from|join|into|update)\\s+[\"`\\[]?" + regexp.QuoteMeta(table) + "\\b")
}

// proofMethods are the calls that tie a statement to the ownership
// package's proof for one table, when one of their arguments names that
// table: a policy's Visible, VisibleUnder, Check and Create calls, and a grant's or
// scope's Where, WhereAs, Owner and Record.
var proofMethods = map[string]bool{"Visible": true, "VisibleUnder": true, "Check": true, "Create": true, "CreateUnder": true, "CreateOnBehalf": true, "CreateFor": true, "CreateForTenant": true,
	"Grant": true, "Where": true, "WhereAs": true, "Owner": true, "Record": true}

// aliasRe matches SQL that gives a table another name, such as
// FROM requests r or JOIN requests AS r, and captures the name.
func aliasRe(table string) *regexp.Regexp {
	return regexp.MustCompile("(?i)\\b(?:from|join|update)\\s+[\"`\\[]?" + regexp.QuoteMeta(table) + "[\"`\\]]?\\s+(?:as\\s+)?[\"`\\[]?([a-z_][a-z0-9_]*)")
}

// sqlWords are the words that may follow a table's name without naming it
// again.
var sqlWords = map[string]bool{
	"where": true, "join": true, "left": true, "right": true, "inner": true, "outer": true, "cross": true, "full": true,
	"natural": true, "on": true, "using": true, "set": true, "order": true, "group": true, "limit": true, "having": true,
	"union": true, "except": true, "intersect": true, "window": true, "indexed": true, "not": true, "returning": true,
	"offset": true, "values": true, "default": true,
}

// aliasFindings warns about SQL in fn that gives a table another name, when
// fn takes that table's condition from Where: the condition names the
// table's columns as "table"."column", which an alias hides from the query.
func aliasFindings(fn *ast.FuncDecl, refs map[string]*regexp.Regexp, add func(ast.Node, string)) {
	viaWhere, viaAs := map[string]bool{}, map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Where" && sel.Sel.Name != "WhereAs") {
			return true
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if name, err := strconv.Unquote(lit.Value); err == nil && refs[name] != nil {
				if sel.Sel.Name == "Where" {
					viaWhere[name] = true
				} else {
					viaAs[name] = true
				}
			}
		}
		return true
	})
	// A function that also takes the table's condition from WhereAs is
	// taken to use it for the aliased statement.
	for name := range viaAs {
		delete(viaWhere, name)
	}
	if len(viaWhere) == 0 {
		return
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		sqlText, err := strconv.Unquote(lit.Value)
		if err != nil || !sqlVerbRe.MatchString(sqlText) {
			return true
		}
		for table := range viaWhere {
			for _, m := range aliasRe(table).FindAllStringSubmatch(sqlText, -1) {
				if alias := strings.ToLower(m[1]); !sqlWords[alias] && alias != table {
					add(lit, fmt.Sprintf("this SQL calls %s %q, but the condition from Where(%q, ...) names the table as %q, so the query cannot see it; take the condition from WhereAs(%q, ..., %q), or drop the alias", table, alias, table, table, table, alias))
				}
			}
		}
		return true
	})
}

func checkOwnershipCode(root string, m *manifest.Manifest) []finding {
	refs := map[string]*regexp.Regexp{}
	for _, r := range m.Records {
		refs[r.Table] = tableRefRe(r.Table)
	}
	var out []finding
	unrestricted := map[string]map[string]string{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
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
		rel, _ := filepath.Rel(root, path)
		dir := filepath.Dir(path)
		if _, ok := unrestricted[dir]; !ok {
			unrestricted[dir] = unrestrictedVars(dir)
		}
		out = append(out, lintOwnershipFile(path, rel, refs, readableByAll(m), unrestricted[dir])...)
		return nil
	})
	return out
}

// unrestrictedVars maps each package-level variable in the Go package in
// dir that holds ownership.Unrestricted to the table it names, so that a
// statement that takes its condition from that variable's Scope is tied to
// the table, wherever in the package the variable is declared.
func unrestrictedVars(dir string) map[string]string {
	out := map[string]string{}
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					call, ok := v.(*ast.CallExpr)
					if !ok || i >= len(vs.Names) || len(call.Args) == 0 {
						continue
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Unrestricted" {
						continue
					}
					if table, ok := stringArg(call.Args[0]); ok {
						out[vs.Names[i].Name] = table
					}
				}
			}
		}
	}
	return out
}

// stringArg returns the value of a string literal.
func stringArg(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// lintOwnershipFile warns about the file's SQL that reaches a declared table
// without a grant or a scope. Each statement is judged by the table it
// reaches, the same way wherever it appears. A statement on a table is
// covered when its function takes an ownership.Grant or ownership.Scope, or
// when the function ties itself to that same table: a Where, WhereAs,
// Owner, Record, Check or Create call naming the table. A scope that reads
// every record, the Scope of an ownership.Unrestricted variable declared
// for the table or a policy's Visible, covers a statement that only reads
// it. A call about another table, or a mere mention of the ownership
// package such as ownership.ErrNotFound, covers nothing.
//
// A statement that only reads a table in openToAll is left alone, because a
// helper that reads such a table, such as the names of the categories,
// cannot show anyone more than its read mode already allows them.
func lintOwnershipFile(path, rel string, refs map[string]*regexp.Regexp, openToAll map[string]bool, unrestricted map[string]string) []finding {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil || f.Name.Name == "ownership" {
		return nil
	}
	local := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == ownershipPkg {
			local = "ownership"
			if imp.Name != nil {
				local = imp.Name.Name
			}
		}
	}
	isOwn := func(e ast.Expr) (string, bool) {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || local == "" {
			return "", false
		}
		id, ok := sel.X.(*ast.Ident)
		return sel.Sel.Name, ok && id.Name == local
	}
	var out []finding
	add := func(n ast.Node, msg string) {
		pos := fset.Position(n.Pos())
		pos.Filename = rel
		out = append(out, finding{pos.String(), "ownership", msg})
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		proven := false // a Grant or Scope parameter covers every table
		takesScope, takesGrant := false, false
		for _, p := range fn.Type.Params.List {
			t := p.Type
			if st, ok := t.(*ast.StarExpr); ok {
				t = st.X
			}
			if name, ok := isOwn(t); ok && (name == "Grant" || name == "Scope") {
				proven = true
				takesScope = takesScope || name == "Scope"
				takesGrant = takesGrant || name == "Grant"
			}
		}
		if takesScope && !takesGrant {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				if s, err := strconv.Unquote(lit.Value); err == nil && changeRe.MatchString(s) {
					add(lit, fmt.Sprintf("%s takes an ownership.Scope and changes rows; a Scope is for reading, and admits records no grant may change, such as another person's under a role or a shared baseline row; change one record with a Grant from Check(..., ownership.Edit) and Grant.Where", fn.Name.Name))
				}
				return true
			})
		}
		// The tables the function ties itself to. A scope that reads every
		// record, from an Unrestricted variable or a policy's Visible or
		// VisibleUnder, ties
		// the function to its table for reading only: it is no proof that
		// the person may add or change a record there.
		named, readNamed := map[string]bool{}, map[string]bool{}
		readScopes := map[string]bool{} // local variables holding such a scope
		isReadScope := func(e ast.Expr) bool {
			switch x := e.(type) {
			case *ast.Ident:
				return readScopes[x.Name]
			case *ast.CallExpr:
				sel, ok := x.Fun.(*ast.SelectorExpr)
				if !ok {
					return false
				}
				if sel.Sel.Name == "Visible" || sel.Sel.Name == "VisibleUnder" {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				return ok && (sel.Sel.Name == "Scope" || sel.Sel.Name == "ScopeIn") && unrestricted[id.Name] != ""
			}
			return false
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok && len(as.Rhs) == 1 && len(as.Lhs) >= 1 && isReadScope(as.Rhs[0]) {
				if id, ok := as.Lhs[0].(*ast.Ident); ok {
					readScopes[id.Name] = true
				}
			}
			return true
		})
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			x, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := isOwn(x.Fun); ok && name == "Unrestricted" {
				add(x, "ownership.Unrestricted is called inside a function, so its reason is missing from the generated records page; declare it as a package-level variable")
			}
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "Record" && len(x.Args) == 2 {
				if name, ok := isOwn(x.Args[1]); ok && name == "Edit" {
					add(x, "Record(..., ownership.Edit) gives the key alone, so the write cannot see whether the record has changed hands since the check; build the statement's WHERE clause with Grant.Where and pass the result to ownership.Changed")
				}
			}
			if proofMethods[sel.Sel.Name] {
				readOnly := sel.Sel.Name == "Visible" || sel.Sel.Name == "VisibleUnder" || isReadScope(sel.X)
				for _, a := range x.Args {
					if table, ok := stringArg(a); ok {
						if readOnly {
							readNamed[table] = true
						} else {
							named[table] = true
						}
					}
				}
			}
			if isReadScope(x) {
				if id, ok := sel.X.(*ast.Ident); ok && unrestricted[id.Name] != "" {
					readNamed[unrestricted[id.Name]] = true
				}
			}
			return true
		})
		aliasFindings(fn, refs, add)
		if proven {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil || !sqlVerbRe.MatchString(s) {
				return true
			}
			readOnly := !writeVerbRe.MatchString(s)
			for table, re := range refs {
				if named[table] || (readOnly && (readNamed[table] || openToAll[table])) {
					continue
				}
				if re.MatchString(s) {
					add(lit, fmt.Sprintf("this SQL reaches %s, which app.yaml declares under records, in %s, which takes no ownership.Grant or ownership.Scope and takes no condition for %s; take one, so that a handler cannot call it without checking first", table, fn.Name.Name, table))
				}
			}
			return true
		})
	}
	return out
}

var (
	createTableRe = regexp.MustCompile("(?is)create\\s+table\\s+(?:if\\s+not\\s+exists\\s+)?[\"`\\[]?([a-z_][a-z0-9_]*)[\"`\\]]?\\s*\\(")
	addColumnRe   = regexp.MustCompile("(?is)alter\\s+table\\s+[\"`\\[]?([a-z_][a-z0-9_]*)[\"`\\]]?\\s+add\\s+(?:column\\s+)?[\"`\\[]?([a-z_][a-z0-9_]*)")
	ownerColRe    = regexp.MustCompile(`(?i)^(owner|created_by|user_id|[a-z0-9_]+_email)$`)
	constraintRe  = regexp.MustCompile(`(?i)^(primary|unique|check|foreign|constraint)$`)
	commentRe     = regexp.MustCompile(`--[^\n]*`)
)

// checkOwnerColumns warns about a migration that gives a table a column
// shaped like an owner's address or id, when the table is not declared under
// records.
func checkOwnerColumns(root string, m *manifest.Manifest) []finding {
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
		warn := func(at int, table, col string) {
			if _, ok := m.RecordFor(strings.ToLower(table)); ok {
				return
			}
			out = append(out, finding{fmt.Sprintf("%s:%d", rel, lineAt(at)), "ownership",
				fmt.Sprintf("%s.%s looks like the owner of each record, but records in app.yaml does not declare %s; declare it, with who may read and change the records", table, col, table)})
		}
		for _, mm := range createTableRe.FindAllStringSubmatchIndex(src, -1) {
			table := src[mm[2]:mm[3]]
			body, start := parenBody(src, mm[1]-1)
			for _, part := range splitTop(body) {
				col := strings.Trim(firstWord(part.text), "\"`[]")
				if col != "" && !constraintRe.MatchString(col) && ownerColRe.MatchString(col) {
					warn(start+part.at, table, col)
				}
			}
		}
		for _, mm := range addColumnRe.FindAllStringSubmatchIndex(src, -1) {
			if col := src[mm[4]:mm[5]]; ownerColRe.MatchString(col) {
				warn(mm[4], src[mm[2]:mm[3]], col)
			}
		}
	}
	return out
}

// parenBody returns the text inside the parenthesis that opens at open, and
// the offset where that text begins.
func parenBody(s string, open int) (string, int) {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[open+1 : i], open + 1
			}
		}
	}
	return s[open+1:], open + 1
}

type part struct {
	text string
	at   int
}

// splitTop splits a column list at the commas outside any parenthesis.
func splitTop(s string) []part {
	var out []part
	depth, start := 0, 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || (s[i] == ',' && depth == 0) {
			txt := s[start:i]
			lead := len(txt) - len(strings.TrimLeft(txt, " \t\r\n"))
			out = append(out, part{strings.TrimSpace(txt), start + lead})
			start = i + 1
			continue
		}
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
	}
	return out
}

func firstWord(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}
