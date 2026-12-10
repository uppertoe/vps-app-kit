// target: internal/c6reviewer/names (package names_test)
//
// "There is no function from a string to a Name" (design, "The vocabulary
// is fixed in the kit"), and Emit refuses a Name app.yaml does not
// declare. These tests check every way an app could hold a Name that is
// not one of the six: a composite literal, a conversion, a zero value, a
// decoder, a method that writes into a Name, an exported function, and
// reassigning the exported variables. unsafe and reflect are out of scope.
package names_test

import (
	"context"
	"database/sql"
	"encoding"
	"encoding/gob"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/uppertoe/vps-app-kit/events"
	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

// goTool runs the go command in this package's directory.
func goTool(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	out, err := goTool(t, "env", "GOMOD")
	if err != nil || strings.TrimSpace(out) == "" {
		t.Fatalf("go env GOMOD: %v %s", err, out)
	}
	return filepath.Dir(strings.TrimSpace(out))
}

// compiles reports whether a main package with body compiles inside the
// module, as an app's code would. It uses an overlay, so nothing is written
// into the source tree.
func compiles(t *testing.T, body string) (bool, string) {
	t.Helper()
	root := moduleRoot(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	prog := "package main\n\nimport \"github.com/uppertoe/vps-app-kit/events\"\n\nvar _ events.Name\n\n" + body + "\n\nfunc main() {}\n"
	if err := os.WriteFile(src, []byte(prog), 0o600); err != nil {
		t.Fatal(err)
	}
	virt := filepath.Join(root, "internal", "zz_c6reviewer_neg", "main.go")
	ov, _ := json.Marshal(map[string]any{"Replace": map[string]string{virt: src}})
	ovPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(ovPath, ov, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-overlay", ovPath, "-o", os.DevNull, "./internal/zz_c6reviewer_neg")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return err == nil, string(out)
}

// No app code can write a Name with text of its choosing. The control
// proves the harness compiles a correct program, so each refusal is the
// compiler's, not the harness's.
func TestNoNameFromAString(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the compiler")
	}
	if ok, out := compiles(t, "var a = events.BookingMade\nvar b events.Name\nvar c = a == b"); !ok {
		t.Fatalf("the control program does not compile, so this test proves nothing:\n%s", out)
	}
	for _, body := range []string{
		`var n = events.Name{"free text"}`,
		`var n = events.Name{s: "free text"}`,
		`var n = events.Name("free text")`,
		`type fake struct{ s string }
var n = events.Name(fake{"free text"})`,
		`type fake = struct{ s string }
var n events.Name = fake{"free text"}`,
		`func f() { var n events.Name; n.s = "free text"; _ = n }`,
	} {
		if ok, _ := compiles(t, body); ok {
			t.Errorf("app code compiles a Name holding chosen text:\n%s", body)
		}
	}
}

func eventsDir(t *testing.T) string {
	t.Helper()
	out, err := goTool(t, "list", "-f", "{{.Dir}}", "github.com/uppertoe/vps-app-kit/events")
	if err != nil {
		t.Fatalf("go list: %v %s", err, out)
	}
	return strings.TrimSpace(out)
}

func isName(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name == "Name"
	case *ast.StarExpr:
		return isName(x.X)
	case *ast.ArrayType:
		return isName(x.Elt)
	case *ast.MapType:
		return isName(x.Value) || isName(x.Key)
	}
	return false
}

func isPtrName(e ast.Expr) bool {
	s, ok := e.(*ast.StarExpr)
	return ok && isName(s.X)
}

// Reads the events package's source: no exported function or method takes
// anything and gives back a Name (a lookup by wire name is a function from
// a string to a Name), no method has a *Name receiver (a decoder writes
// into a Name), no exported function takes a *Name, and the package has
// no init and reads no environment at load time.
func TestEventsAPIHasNoWayIntoAName(t *testing.T) {
	dir := eventsDir(t)
	fset := token.NewFileSet()
	//lint:ignore SA1019 the test reads the package source; build tags do not matter here
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		for fname, f := range p.Files {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				where := fmt.Sprintf("%s: %s", filepath.Base(fname), fd.Name.Name)
				if fd.Name.Name == "init" && fd.Recv == nil {
					t.Errorf("%s: the package has an init function; importing it must change nothing", where)
				}
				if fd.Recv != nil && len(fd.Recv.List) == 1 && isPtrName(fd.Recv.List[0].Type) {
					t.Errorf("%s: a method on *Name can write into a Name", where)
				}
				if !fd.Name.IsExported() {
					continue
				}
				nparams := 0
				if fd.Type.Params != nil {
					for _, fld := range fd.Type.Params.List {
						nparams += max(1, len(fld.Names))
						if isPtrName(fld.Type) {
							t.Errorf("%s takes a *Name", where)
						}
					}
				}
				if fd.Recv != nil && len(fd.Recv.List) == 1 {
					// A method on Name itself reads the receiver; it is not
					// a way in unless it returns a different Name.
					if isName(fd.Recv.List[0].Type) {
						nparams++
					}
				}
				if fd.Type.Results != nil && nparams > 0 {
					for _, fld := range fd.Type.Results.List {
						if isName(fld.Type) {
							t.Errorf("%s takes arguments and returns a Name: a way to choose a Name", where)
						}
					}
				}
			}
			// Package-level variables initialised from the environment.
			ast.Inspect(f, func(n ast.Node) bool {
				gd, ok := n.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					return true
				}
				ast.Inspect(gd, func(m ast.Node) bool {
					if sel, ok := m.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && strings.HasPrefix(sel.Sel.Name, "Getenv") || ok && id.Name == "os" && sel.Sel.Name == "LookupEnv" {
							t.Errorf("%s: a package variable reads the environment at load time", filepath.Base(fname))
						}
					}
					return true
				})
				return false
			})
		}
	}
}

// A Name satisfies no decoding interface, so no decoder, flag or database
// scan can fill one; json, yaml and gob leave a Name as it was.
func TestNoDecoderFillsAName(t *testing.T) {
	var n events.Name
	checks := map[string]bool{}
	_, checks["encoding.TextUnmarshaler"] = any(&n).(encoding.TextUnmarshaler)
	_, checks["encoding.BinaryUnmarshaler"] = any(&n).(encoding.BinaryUnmarshaler)
	_, checks["json.Unmarshaler"] = any(&n).(json.Unmarshaler)
	_, checks["yaml.Unmarshaler"] = any(&n).(yaml.Unmarshaler)
	_, checks["sql.Scanner"] = any(&n).(sql.Scanner)
	_, checks["gob.GobDecoder"] = any(&n).(gob.GobDecoder)
	_, checks["flag.Value"] = any(&n).(flag.Value)
	_, checks["fmt.Scanner"] = any(&n).(fmt.Scanner)
	for iface, has := range checks {
		if has {
			t.Errorf("*events.Name implements %s, which is a function from text to a Name", iface)
		}
	}
	//lint:ignore SA9005 the test proves a Name cannot be decoded
	_ = json.Unmarshal([]byte(`{"s":"free text","S":"free text"}`), &n)
	//lint:ignore SA9005 the test proves a Name cannot be decoded
	_ = json.Unmarshal([]byte(`"free text"`), &n)
	_ = yaml.Unmarshal([]byte("s: free text\n"), &n)
	_ = yaml.Unmarshal([]byte("free text\n"), &n)
	if n != (events.Name{}) {
		t.Errorf("a decoder wrote into a Name: %v", n)
	}
}

// The six values are distinct and none is the zero Name.
func TestVocabularyValuesDistinct(t *testing.T) {
	seen := map[events.Name]string{}
	for wire, n := range fixture.Vocabulary() {
		if n == (events.Name{}) {
			t.Errorf("%s is the zero Name", wire)
		}
		if other, dup := seen[n]; dup {
			t.Errorf("%s and %s are the same Name", wire, other)
		}
		seen[n] = wire
	}
	if len(seen) != 6 {
		t.Errorf("vocabulary has %d values, want 6", len(seen))
	}
}

// The zero Name, which any app can write, is refused even when every
// vocabulary name is declared, and it enqueues and sends nothing.
func TestZeroNameRefused(t *testing.T) {
	r := fixture.NewRig(t, fixture.AllEvents, fixture.Behaviour{}, 1)
	fixture.Start(t, r.Q)
	var zero events.Name
	if err := fixture.Emit(fixture.Member("alpha"), r.E, zero); err == nil {
		t.Error("Emit accepted the zero Name")
	}
	if err := fixture.Emit(fixture.Member("alpha"), r.E, events.Name{}); err == nil {
		t.Error("Emit accepted events.Name{}")
	}
	time.Sleep(200 * time.Millisecond)
	if rows := fixture.Rows(t, r.DB, fixture.Kind); len(rows) != 0 {
		t.Errorf("the zero Name enqueued %d jobs", len(rows))
	}
	if n := len(r.EP.Requests()); n != 0 {
		t.Errorf("the zero Name reached the endpoint %d times", n)
	}
}

// A Name app.yaml does not declare is refused, with nothing enqueued, for
// each of the six; the declared one is accepted.
func TestUndeclaredRefused(t *testing.T) {
	for wire := range fixture.Vocabulary() {
		t.Run(wire, func(t *testing.T) {
			r := fixture.NewRig(t, "events: ["+wire+"]\n", fixture.Behaviour{}, 1)
			for other, n := range fixture.Vocabulary() {
				err := fixture.Emit(fixture.Member("alpha"), r.E, n)
				if other == wire && err != nil {
					t.Errorf("the declared %s was refused: %v", other, err)
				}
				if other != wire && err == nil {
					t.Errorf("the undeclared %s was accepted", other)
				}
			}
			rows := fixture.Rows(t, r.DB, fixture.Kind)
			if len(rows) != 1 {
				t.Fatalf("%d jobs enqueued, want 1 (the declared name)", len(rows))
			}
			var p map[string]string
			_ = json.Unmarshal(rows[0].Payload, &p)
			if p["event"] != wire {
				t.Errorf("the job carries %q, want %q", p["event"], wire)
			}
		})
	}
}

// The exported variables can be reassigned by any app (they are var, not
// const). Whatever an app assigns, Emit sends only wire names from the
// fixed vocabulary, and the zero Name stays refused: the kit's check must
// not read the variables it exports.
func TestReassignedVariablesCannotWidenTheVocabulary(t *testing.T) {
	saved := []events.Name{events.BookingMade, events.BookingCancelled, events.RequestSubmitted, events.RequestResolved, events.AccessRefused, events.LoanMade}
	t.Cleanup(func() {
		events.BookingMade, events.BookingCancelled, events.RequestSubmitted, events.RequestResolved, events.AccessRefused, events.LoanMade =
			saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
	})
	// Every variable set to the zero Name, before the emitter is built.
	events.BookingMade, events.BookingCancelled, events.RequestSubmitted, events.RequestResolved, events.AccessRefused, events.LoanMade =
		events.Name{}, events.Name{}, events.Name{}, events.Name{}, events.Name{}, events.Name{}
	r := fixture.NewRig(t, fixture.AllEvents, fixture.Behaviour{}, 1)
	fixture.Start(t, r.Q)
	if err := fixture.Emit(fixture.Member("alpha"), r.E, events.Name{}); err == nil {
		t.Error("with the variables zeroed, Emit accepted the zero Name")
	}
	for _, n := range saved {
		_ = fixture.Emit(fixture.Member("alpha"), r.E, n)
	}
	r.Settled(t)
	fixed := fixture.Vocabulary()
	for _, req := range r.EP.Requests() {
		var b map[string]any
		_ = json.Unmarshal(req.Body, &b)
		w, _ := b["event"].(string)
		if _, ok := fixed[w]; !ok {
			t.Errorf("sent event %q, outside the fixed vocabulary", w)
		}
	}
	if got := len(r.EP.Requests()); got != 6 {
		t.Errorf("the six original values sent %d events, want 6", got)
	}
}

var _ = context.Background
