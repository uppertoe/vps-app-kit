package main

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// moduleOf returns the module path that root's go.mod declares, or "".
func moduleOf(root string) string {
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
			return f[1]
		}
	}
	return ""
}

// sqlRules are the SQLite-only constructs an app's SQL must not use. Each
// pattern is matched against every string literal, and against every
// concatenation made only of string literals, so that splitting a keyword
// across two literals does not hide it.
var sqlRules = []struct {
	re  *regexp.Regexp
	msg string
}{
	{regexp.MustCompile(`(?i)\bpragma\s+(\w+\s*\.\s*)?\w+\s*(=|\(|;|$)`),
		"a PRAGMA changes the connection the whole app shares; package sqlitex sets every connection, so ask for the setting there"},
	{regexp.MustCompile(`(?i)\bpragma_\w+\s*\(`),
		"a pragma_ function reads SQLite's schema; an app's SQL names its own tables"},
	{regexp.MustCompile(`(?i)\bsqlite_(temp_)?(schema|master)\b`),
		"sqlite_schema is SQLite's own catalogue; an app's SQL names its own tables"},
	{regexp.MustCompile(`(?i)\b(datetime|date|time|julianday|strftime|unixepoch|timediff)\s*\([^)]*['"]now['"]|\bunixepoch\s*\(\s*\)|\bcurrent_(timestamp|date|time)\b`),
		"the database's clock bypasses the test clock; take the time in Go (package wallclock, or time.Now in UTC) and pass it as a parameter"},
}

// lintSQL applies sqlRules to f's string literals.
func lintSQL(f *ast.File, add func(ast.Node, string, string)) {
	covered := map[*ast.BasicLit]bool{}
	check := func(n ast.Node, s string) {
		for _, r := range sqlRules {
			if r.re.MatchString(s) {
				add(n, "sql", r.msg)
				return
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.ADD {
				return true
			}
			var lits []*ast.BasicLit
			if s, ok := foldStrings(x, &lits); ok {
				for _, l := range lits {
					covered[l] = true
				}
				check(x, s)
				return false
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING && !covered[x] {
				if s, err := strconv.Unquote(x.Value); err == nil {
					check(x, s)
				}
			}
		}
		return true
	})
}

// foldStrings joins a concatenation made only of string literals.
func foldStrings(e ast.Expr, lits *[]*ast.BasicLit) (string, bool) {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return foldStrings(x.X, lits)
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		if err != nil {
			return "", false
		}
		*lits = append(*lits, x)
		return s, true
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		a, ok := foldStrings(x.X, lits)
		if !ok {
			return "", false
		}
		b, ok := foldStrings(x.Y, lits)
		return a + b, ok
	}
	return "", false
}
