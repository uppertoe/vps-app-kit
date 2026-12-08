package main

import (
	"fmt"
	"strings"
	"testing"
)

const lendGo = `package web

import (
	"encoding/json"
	"net/http"

	"github.com/uppertoe/vps-app-kit/ownership"
)

var onLoan = ownership.Unrestricted("loans", "An administrator records each loan")

func (s *Server) lend(w http.ResponseWriter, r *http.Request) {
	email, ok := address(r.FormValue("borrower_email"))
	_ = ok
	s.store.Lend(r.Context(), onLoan.CreateFor(email))
}

func (s *Server) lendJSON(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.store.Lend(r.Context(), onLoan.CreateUnderFor(r.PathValue("id"), in.Email))
}

func (s *Server) direct(w http.ResponseWriter, r *http.Request) {
	s.store.Lend(r.Context(), onLoan.CreateFor(r.URL.Query().Get("to")))
}
`

const jobGo = `package web

import "context"

// A scheduled job names the owner from the app's own data: no warning.
func (s *Server) remind(ctx context.Context, email string) {
	s.store.Lend(ctx, onLoan.CreateFor(email))
}

// CreateFor on any receiver is matched by its name, whatever the
// receiver's type: a warning.
func (s *Server) other(r *http.Request) {
	s.thing.CreateFor(r.FormValue("x"))
}
`

func TestOwnerFromRequest(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/web/lend.go", lendGo)
	write(t, root, "internal/web/job.go", jobGo)
	write(t, root, "internal/web/lend_test.go", strings.Replace(lendGo, "package web", "package web\n\n// tests may", 1))
	fs := must(checkOwnerFromRequest(root, recordsManifest()))
	got := map[string]bool{}
	for _, f := range fs {
		got[f.pos] = true
		if f.rule != "ownership" || !strings.Contains(f.msg, "create: on_behalf:<role>") {
			t.Errorf("%s: %s", f.pos, f.msg)
		}
	}
	for _, want := range []string{"internal/web/lend.go:15:28", "internal/web/lend.go:21:28", "internal/web/lend.go:25:28", "internal/web/job.go:13:2"} {
		if !got[want] {
			t.Errorf("no warning at %s; got %v", want, fs)
		}
	}
	exact := map[string]string{
		"internal/web/lend.go:15:28": "CreateFor is given a value from the request, so anyone who can send this request can add a record in another person's name. Declare create: on_behalf:<role> and recorded_by in app.yaml, and take the grant from CreateOnBehalf.",
		"internal/web/lend.go:21:28": "CreateUnderFor is given a value from the request, so anyone who can send this request can add a record in another person's name. Declare create: on_behalf:<role> and recorded_by in app.yaml, and take the grant from CreateOnBehalf.",
	}
	for _, f := range fs {
		if want, ok := exact[f.pos]; ok && f.msg != want {
			t.Errorf("%s: %q\nwant %q", f.pos, f.msg, want)
		}
	}
	if len(fs) != 4 {
		t.Errorf("%d warnings, want 4: %v", len(fs), fs)
	}
}

// Each shape of an owner from the request that the check follows, one
// function each, and the shapes it must leave alone.
const shapesGo = `package web

import (
	"net/http"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/ownership"
)

type Server struct {
	loans ownership.Everyone
	other ownership.Everyone
}

func NewServer() *Server {
	s := &Server{other: ownership.Unrestricted("loans", "A field set in a literal")}
	s.loans = ownership.Unrestricted("loans", "A field set by assignment")
	return s
}

// HANDED: a helper that is handed the request.
func (s *Server) handed(w http.ResponseWriter, r *http.Request) {
	email := borrowerFrom(r)
	s.loans.CreateFor(email)
}

// ROOT: a field of a variable set from the request.
func (s *Server) rooted(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email string }
	in.Email = r.FormValue("email")
	s.other.CreateFor(in.Email)
}

// RANGE: a value a range over the request yields.
func (s *Server) ranged(w http.ResponseWriter, r *http.Request) {
	for _, e := range r.Form["email"] {
		s.loans.CreateFor(e)
	}
}

// LOCAL: a local variable holding an Unrestricted value.
func (s *Server) local(w http.ResponseWriter, r *http.Request) {
	every := ownership.Unrestricted("loans", "Inside a function")
	every.CreateFor(r.PostFormValue("email"))
}

// LITERAL: a handler held by a package-level variable.
var lend = func(w http.ResponseWriter, req *http.Request) {
	onLoan.CreateFor(req.FormValue("email"))
}

// HELPER: a value from the request handed to a helper of the package.
func (s *Server) viaHelper(w http.ResponseWriter, r *http.Request) {
	s.lendTo(r.FormValue("email"))
}

func (s *Server) lendTo(email string) {
	s.loans.CreateFor(email)
}

// The gateway's identity is not the sender's words: no warning.
func (s *Server) fromGateway(w http.ResponseWriter, r *http.Request) {
	who, _ := gateway.From(r.Context())
	s.loans.CreateFor(who.Email)
}

func borrowerFrom(r *http.Request) string { return r.FormValue("email") }
`

func TestOwnerFromRequestShapes(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/web/lend.go", lendGo)
	write(t, root, "internal/web/shapes.go", shapesGo)
	src := strings.Split(shapesGo, "\n")
	lineOf := func(marker string) string {
		for i, l := range src {
			if strings.Contains(l, "// "+marker+":") {
				for j := i + 1; j < len(src); j++ {
					if strings.Contains(src[j], "CreateFor(") {
						return fmt.Sprintf("internal/web/shapes.go:%d:", j+1)
					}
				}
			}
		}
		t.Fatalf("no %s in the fixture", marker)
		return ""
	}
	var got []string
	for _, f := range must(checkOwnerFromRequest(root, recordsManifest())) {
		if strings.HasPrefix(f.pos, "internal/web/shapes.go") {
			got = append(got, f.pos)
		}
	}
	all := strings.Join(got, " ")
	for _, shape := range []string{"HANDED", "ROOT", "RANGE", "LOCAL", "LITERAL", "HELPER"} {
		if !strings.Contains(all, lineOf(shape)) {
			t.Errorf("%s: no warning at %s; got %v", shape, lineOf(shape), got)
		}
	}
	if len(got) != 6 {
		t.Errorf("%d warnings, want 6 (the gateway's identity is not from the request): %v", len(got), got)
	}
	// A package merely named gateway is not the kit's: what it reads from
	// the request is the sender's words.
	write(t, root, "internal/web/shapes.go", `package web

import (
	"net/http"

	"example.org/other/gateway"
)

func (s *Server) lookAlike(w http.ResponseWriter, r *http.Request) {
	s.loans.CreateFor(gateway.Borrower(r))
}
`)
	n := 0
	for _, f := range must(checkOwnerFromRequest(root, recordsManifest())) {
		if strings.HasPrefix(f.pos, "internal/web/shapes.go") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a package named gateway that is not the kit's: %d warnings, want 1", n)
	}
}
